// Package domain implements Yak's authorization-aware operations. Every
// board mutation runs in one transaction that locks the board control row,
// checks conditions, changes state, appends events at transactional
// positions, and stores its idempotency receipt (design §12.1).
package domain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/events"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlstore"
	"github.com/dustywusty/yak/internal/storage"
)

// Error is a protocol error rendered as application/problem+json.
type Error struct {
	Status int
	Code   string
	Detail string
	Extra  map[string]any
}

func (e *Error) Error() string { return e.Code + ": " + e.Detail }

func E(status int, code, format string, a ...any) *Error {
	return &Error{Status: status, Code: code, Detail: fmt.Sprintf(format, a...)}
}

func Validation(format string, a ...any) *Error { return E(400, "validation_failed", format, a...) }
func Forbidden(format string, a ...any) *Error  { return E(403, "forbidden", format, a...) }
func NotFound(what string) *Error               { return E(404, "not_found", "%s not found", what) }

var errUnauthenticated = E(401, "unauthenticated", "missing, invalid, expired, or revoked credential")

// Config holds advertised limits and retention policies (discovery).
type Config struct {
	Version              string
	IdempotencyRetention time.Duration
	EventRetention       time.Duration
	SnapshotTTL          time.Duration
	SnapshotMaxItems     int
	MaxWait              time.Duration
	MaxTextBytes         int
	MaxTitleBytes        int
	MaxLabelsPerMessage  int
	MaxLabelValueBytes   int
	MaxPageSize          int
	DefaultPageSize      int
	EventScanBatch       int
	CredentialDefaultTTL time.Duration
	CredentialMaxTTL     time.Duration

	// P2 tasks (spec/p2-tasks.md TASK-002).
	ClaimLeaseDefault      time.Duration
	ClaimLeaseMin          time.Duration
	ClaimLeaseMax          time.Duration
	MaxBatchTasks          int
	MaxDependenciesPerTask int
	MaxTaskResultBytes     int
	MaxEvidenceItems       int
	MaxClaimWait           time.Duration
}

func DefaultConfig() Config {
	return Config{
		Version:              "0.1.0-dev",
		IdempotencyRetention: 24 * time.Hour,
		EventRetention:       30 * 24 * time.Hour,
		SnapshotTTL:          10 * time.Minute,
		SnapshotMaxItems:     10000,
		MaxWait:              30 * time.Second,
		MaxTextBytes:         64 * 1024,
		MaxTitleBytes:        300,
		MaxLabelsPerMessage:  64,
		MaxLabelValueBytes:   256,
		MaxPageSize:          200,
		DefaultPageSize:      50,
		EventScanBatch:       500,
		CredentialDefaultTTL: 30 * 24 * time.Hour,
		CredentialMaxTTL:     365 * 24 * time.Hour,

		ClaimLeaseDefault:      120 * time.Second,
		ClaimLeaseMin:          15 * time.Second,
		ClaimLeaseMax:          300 * time.Second,
		MaxBatchTasks:          100,
		MaxDependenciesPerTask: 100,
		MaxTaskResultBytes:     16384,
		MaxEvidenceItems:       50,
		MaxClaimWait:           30 * time.Second,
	}
}

// Service is the domain layer. It is safe for concurrent use.
type Service struct {
	DB      sqlstore.Pool
	Storage storage.Database
	Cfg     Config
	Hub     *Hub
	Now     func() time.Time
	// ClaimKeys encrypts claim-proof replay material (ADR-0004 §3). Nil
	// means claim_proof_replay is false and no ciphertext is stored.
	ClaimKeys      *ClaimKeyring
	localHomeBoard atomic.Pointer[string] // set by embedded workspace startup
}

func New(db sqlstore.Pool, cfg Config) *Service {
	return &Service{
		DB:      db,
		Storage: sqlstore.Database{Pool: db},
		Cfg:     cfg,
		Hub:     NewHub(),
		// Match the precision of stored timestamps and event payloads.
		Now: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) },
	}
}

// Principal is the authenticated caller: the effective actor and the
// credential that bounds its authority.
type Principal struct {
	MayManageCredentials bool
	MayDelegate          bool
	ActorID              string
	Handle               string
	ServerAdmin          bool // actor attribute AND credential scope
	CredentialID         string
	Scopes               []string
	BoardIDs             []string // nil = no board restriction
	ChannelPath          string   // exact credential ceiling; empty is unrestricted
	ExpiresAt            time.Time
	RunID                string
	directoryHome        string // live home-board grant ceiling on exchanged project credentials
	// System marks server housekeeping (the claim-expiry sweeper). It holds
	// no grants; its board transactions skip the visibility check.
	System bool
}

func (p *Principal) boardInScope(boardID string) bool {
	if p.BoardIDs == nil {
		return true
	}
	for _, b := range p.BoardIDs {
		if b == boardID {
			return true
		}
	}
	return false
}

// Board is the locked board state inside a mutation.
type Board = storage.Board

// PendingEvent is appended inside a board transaction.
type PendingEvent struct {
	Type         string
	ChannelID    string
	ThreadID     string
	ResourceType string
	ResourceID   string
	Revision     int64
	Payload      any
	Facets       []events.Facet
	EffectiveAt  time.Time
}

// btx is one board mutation transaction.
type btx struct {
	sqlstore.Tx
	ctx    context.Context
	s      *Service
	p      *Principal
	board  Board
	head   int64
	now    time.Time
	policy *authz.Policy
	chans  map[string]channelRow // by path
}

func (b *btx) emit(ev PendingEvent) (int64, error) {
	b.head++
	if ev.EffectiveAt.IsZero() {
		ev.EffectiveAt = b.now
	}
	payload, err := json.Marshal(ev.Payload)
	if err != nil {
		return 0, err
	}
	facets, err := json.Marshal(ev.Facets)
	if err != nil {
		return 0, err
	}
	err = b.AppendEvent(b.ctx, storage.Event{
		BoardID: b.board.ID, Position: b.head, ID: ids.New("evt"), Type: ev.Type,
		ActorID: b.p.ActorID, CredentialID: b.p.CredentialID, RunID: b.p.RunID,
		ChannelID: ev.ChannelID, ThreadID: ev.ThreadID, ResourceType: ev.ResourceType,
		ResourceID: ev.ResourceID, Revision: ev.Revision, Payload: payload, Facets: facets,
		RecordedAt: b.now, EffectiveAt: ev.EffectiveAt,
	})
	return b.head, err
}

func (b *btx) audit(action, targetType, targetID, reason string, meta map[string]any) error {
	return writeAudit(b.ctx, b.Tx, b.now, &b.board.ID, b.p, action, targetType, targetID, reason, meta)
}

func writeAudit(ctx context.Context, tx pgx.Tx, now time.Time, boardID *string, p *Principal, action, targetType, targetID, reason string, meta map[string]any) error {
	if meta == nil {
		meta = map[string]any{}
	}
	mb, _ := json.Marshal(meta)
	var r *string
	if reason != "" {
		r = &reason
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_events(id, board_id, actor_id, credential_id, action, target_type, target_id, reason, metadata, recorded_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, ids.New("aud"), boardID, p.ActorID, p.CredentialID, action, targetType, targetID, r, json.RawMessage(mb), now)
	return err
}

// Idem describes the idempotency scope of a mutation (ADR-003).
type Idem struct {
	Key       string
	Namespace string // board ID or "server"
	Method    string
	Path      string
	Request   any // normalized request; its canonical JSON is fingerprinted
}

func (i *Idem) fingerprint() []byte {
	b, _ := json.Marshal(i.Request)
	h := sha256.Sum256(append([]byte(i.Method+" "+i.Path+"\n"), b...))
	return h[:]
}

func (i *Idem) receiptKey(actorID string) storage.ReceiptKey {
	return storage.ReceiptKey{ActorID: actorID, Namespace: i.Namespace, Method: i.Method, Path: i.Path, Key: i.Key}
}

// Result identifies the committed resource of a mutation. On idempotent
// replay the HTTP layer regenerates the current, authorized projection of
// that resource rather than returning stored bytes, so redaction applies.
type Result struct {
	Status       int
	ResourceType string
	ResourceID   string
	Replayed     bool
	Body         any // set on first execution; nil on replay
}

// checkReceipt reserves the key until commit and compares the normalized request.
func (s *Service) checkReceipt(ctx context.Context, tx storage.Writer, p *Principal, idem *Idem) (*Result, error) {
	if idem == nil {
		return nil, nil
	}
	r, err := tx.ReserveReceipt(ctx, idem.receiptKey(p.ActorID))
	if err != nil || r == nil {
		return nil, err
	}
	if !bytes.Equal(r.Fingerprint, idem.fingerprint()) {
		return nil, E(409, "idempotency_conflict", "Idempotency-Key was already used with different request content")
	}
	return &Result{Status: r.Status, ResourceType: r.ResourceType, ResourceID: r.ResourceID, Replayed: true}, nil
}

func (s *Service) storeReceipt(ctx context.Context, tx storage.Writer, p *Principal, idem *Idem, r *Result, now time.Time) error {
	if idem == nil {
		return nil
	}
	return tx.SaveReceipt(ctx, idem.receiptKey(p.ActorID), storage.Receipt{
		Fingerprint: idem.fingerprint(), Status: r.Status, ResourceType: r.ResourceType, ResourceID: r.ResourceID,
		CreatedAt: now, ExpiresAt: now.Add(s.Cfg.IdempotencyRetention),
	})
}

// boardMutation runs fn inside a board transaction. Lock order: idempotency
// advisory lock, then the board_heads row, then resource rows.
func (s *Service) boardMutation(ctx context.Context, p *Principal, boardID string, idem *Idem, fn func(b *btx) (*Result, error)) (*Result, error) {
	var out *Result
	var advanced bool
	err := pgx.BeginFunc(ctx, s.DB, func(native pgx.Tx) error {
		tx := sqlstore.Tx{Tx: native}
		if r, err := s.checkReceipt(ctx, tx, p, idem); err != nil || r != nil {
			out = r
			return err
		}
		board, head, err := tx.LockBoard(ctx, boardID)
		if errors.Is(err, storage.ErrBoardNotFound) {
			return NotFound("board")
		}
		if err != nil {
			return err
		}
		b := &btx{Tx: tx, ctx: ctx, s: s, p: p, board: board, head: head}
		// Authoritative time is sampled after acquiring the board lock.
		b.now = s.Now()
		pol, chans, err := s.loadPolicy(ctx, tx, p, &b.board)
		if err != nil {
			return err
		}
		if !p.System && !pol.IsBoardAdmin() && !pol.HasAnyAllow() {
			return NotFound("board")
		}
		b.policy, b.chans = pol, chans
		res, err := fn(b)
		if err != nil {
			return err
		}
		if b.head != head {
			advanced = true
			if err := tx.PublishHead(ctx, boardID, b.head); err != nil {
				return err
			}
		}
		if err := s.storeReceipt(ctx, tx, p, idem, res, b.now); err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return nil, E(409, "already_exists", "a resource with these unique attributes already exists")
		}
		return nil, err
	}
	if advanced {
		s.Hub.Notify(boardID)
	}
	return out, nil
}

// serverMutation runs fn in a transaction for server-namespace operations.
func (s *Service) serverMutation(ctx context.Context, p *Principal, idem *Idem, fn func(tx pgx.Tx, now time.Time) (*Result, error)) (*Result, error) {
	var out *Result
	err := pgx.BeginFunc(ctx, s.DB, func(native pgx.Tx) error {
		tx := sqlstore.Tx{Tx: native}
		if r, err := s.checkReceipt(ctx, tx, p, idem); err != nil || r != nil {
			out = r
			return err
		}
		now := s.Now()
		res, err := fn(tx, now)
		if err != nil {
			return err
		}
		if err := s.storeReceipt(ctx, tx, p, idem, res, now); err != nil {
			return err
		}
		out = res
		return nil
	})
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return nil, E(409, "already_exists", "a resource with these unique attributes already exists")
		}
		return nil, err
	}
	return out, nil
}

// querier is satisfied by both the pool and transactions.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type channelRow struct {
	ID         string
	Path       string
	AccessMode string
	CreatedBy  string
	CreatedAt  time.Time
}

// loadPolicy evaluates the caller's policy for a board and returns every
// channel on the board keyed by path.
func (s *Service) loadPolicy(ctx context.Context, q querier, p *Principal, board *Board) (*authz.Policy, map[string]channelRow, error) {
	pol := &authz.Policy{IsOwner: board.OwnerActorID == p.ActorID, Scopes: p.Scopes, BoardInScope: p.boardInScope(board.ID), ChannelPath: p.ChannelPath}
	if p.directoryHome != "" {
		// The project credential's scopes never grow. Its existing authority
		// also depends on the agent's live access at the home channel.
		home := *p
		home.BoardIDs, home.directoryHome = []string{p.directoryHome}, ""
		policy, _, err := s.loadPolicy(ctx, q, &home, &Board{ID: p.directoryHome})
		if err != nil {
			return nil, nil, err
		}
		if !policy.Has("general", authz.Read) {
			pol.BoardInScope = false
		} else if !policy.Has("general", authz.Post) {
			pol.Scopes = []string{authz.Read}
		}
	}
	rows, err := q.Query(ctx, `SELECT id, pattern, capabilities, effect FROM grants
		WHERE board_id=$1 AND revoked_at IS NULL AND (subject_type='any_actor' OR subject_actor_id=$2)`, board.ID, p.ActorID)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var g authz.Grant
		if err := rows.Scan(&g.ID, &g.Pattern, &g.Caps, &g.Effect); err != nil {
			return nil, nil, err
		}
		pol.Grants = append(pol.Grants, g)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	chans, err := loadChannels(ctx, q, board.ID)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range chans {
		if c.AccessMode == "private" {
			pol.PrivatePaths = append(pol.PrivatePaths, c.Path)
		}
	}
	return pol, chans, nil
}

func loadChannels(ctx context.Context, q querier, boardID string) (map[string]channelRow, error) {
	rows, err := q.Query(ctx, `SELECT id, path, access_mode, created_by, created_at FROM channels WHERE board_id=$1`, boardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]channelRow{}
	for rows.Next() {
		var c channelRow
		if err := rows.Scan(&c.ID, &c.Path, &c.AccessMode, &c.CreatedBy, &c.CreatedAt); err != nil {
			return nil, err
		}
		out[c.Path] = c
	}
	return out, rows.Err()
}

// boardView is a read-side context: board + evaluated policy, no lock.
type boardView struct {
	board  Board
	policy *authz.Policy
	chans  map[string]channelRow
	byID   map[string]channelRow
}

func (v *boardView) canRead(channelID string) (channelRow, bool) {
	c, ok := v.byID[channelID]
	if !ok {
		return c, false
	}
	return c, v.policy.Has(c.Path, authz.Read)
}

func (s *Service) viewBoard(ctx context.Context, q querier, p *Principal, boardID string) (*boardView, error) {
	v := &boardView{}
	err := q.QueryRow(ctx, `SELECT id, name, owner_actor_id, revision, policy_revision, created_at, updated_at FROM boards WHERE id=$1`, boardID).
		Scan(&v.board.ID, &v.board.Name, &v.board.OwnerActorID, &v.board.Revision, &v.board.PolicyRevision, &v.board.CreatedAt, &v.board.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, NotFound("board")
	}
	if err != nil {
		return nil, err
	}
	pol, chans, err := s.loadPolicy(ctx, q, p, &v.board)
	if err != nil {
		return nil, err
	}
	if !pol.IsBoardAdmin() && !pol.HasAnyAllow() {
		return nil, NotFound("board")
	}
	v.policy, v.chans = pol, chans
	v.byID = make(map[string]channelRow, len(chans))
	for _, c := range chans {
		v.byID[c.ID] = c
	}
	return v, nil
}

func (s *Service) historyEpoch(ctx context.Context, q querier) (string, error) {
	var e string
	err := q.QueryRow(ctx, `SELECT history_epoch FROM server_state`).Scan(&e)
	return e, err
}

func jsonOf(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
