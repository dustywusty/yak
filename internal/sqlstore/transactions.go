package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/storage"
)

type Database struct{ Pool Pool }

// Tx embeds the native transaction for domain queries still being ported.
type Tx struct{ pgx.Tx }

var _ storage.Database = Database{}

func (db Database) View(ctx context.Context, fn func(storage.Reader) error) error {
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return pgx.BeginTxFunc(ctx, db.Pool, opts, func(tx pgx.Tx) error {
		return fn(Tx{tx})
	})
}

func (db Database) Update(ctx context.Context, fn func(storage.Writer) error) error {
	return pgx.BeginTxFunc(ctx, db.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error { return fn(Tx{tx}) })
}

func (db Database) Materialize(ctx context.Context, fn func(storage.Materializer) error) error {
	return db.WithSnapshot(ctx, func(tx Tx) error { return fn(tx) })
}

// WithSnapshot also serves materializations that still need native queries.
func (db Database) WithSnapshot(ctx context.Context, fn func(Tx) error) error {
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead}
	err := pgx.BeginTxFunc(ctx, db.Pool, opts, func(tx pgx.Tx) error { return fn(Tx{tx}) })
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "40001" {
		return fmt.Errorf("%w: %w", storage.ErrSnapshotConflict, err)
	}
	return err
}

func (tx Tx) BoardIDs(ctx context.Context) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT board_id FROM board_heads`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (tx Tx) PruneExpired(ctx context.Context) error {
	if _, err := tx.Exec(ctx, `DELETE FROM idempotency_receipts WHERE expires_at < now()`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM snapshot_sessions WHERE expires_at < now() - interval '1 hour'`)
	return err
}

func (tx Tx) PruneEvents(ctx context.Context, id string, before time.Time) error {
	var retained int64
	if err := tx.QueryRow(ctx, `SELECT retained_from_position FROM board_heads WHERE board_id=$1 FOR UPDATE`, id).Scan(&retained); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrBoardNotFound
		}
		return err
	}
	var last *int64
	if err := tx.QueryRow(ctx, `SELECT max(position) FROM events WHERE board_id=$1 AND recorded_at < $2`, id, before).Scan(&last); err != nil {
		return err
	}
	if last == nil || *last < retained {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM events WHERE board_id=$1 AND position <= $2`, id, *last); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE board_heads SET retained_from_position=$2 WHERE board_id=$1`, id, *last+1)
	return err
}

func (tx Tx) BoardPositions(ctx context.Context, id string) (storage.Positions, error) {
	var p storage.Positions
	err := tx.QueryRow(ctx, `SELECT head_position, retained_from_position FROM board_heads WHERE board_id=$1`, id).Scan(&p.Head, &p.RetainedFrom)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, storage.ErrBoardNotFound
	}
	return p, err
}

func (tx Tx) LockBoard(ctx context.Context, id string) (storage.Board, int64, error) {
	var b storage.Board
	var head int64
	err := tx.QueryRow(ctx, `SELECT head_position FROM board_heads WHERE board_id=$1 FOR UPDATE`, id).Scan(&head)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, 0, storage.ErrBoardNotFound
	}
	if err != nil {
		return b, 0, err
	}
	// At READ COMMITTED this statement sees changes committed by the
	// preceding lock holder, including changes on the separate boards row.
	err = tx.QueryRow(ctx, `SELECT id, name, owner_actor_id, revision, policy_revision, created_at, updated_at
		FROM boards WHERE id=$1`, id).Scan(&b.ID, &b.Name, &b.OwnerActorID, &b.Revision, &b.PolicyRevision, &b.CreatedAt, &b.UpdatedAt)
	return b, head, err
}

func (tx Tx) IssueInboxCursor(ctx context.Context, b storage.InboxBoundary) (string, error) {
	var token string
	err := tx.QueryRow(ctx, `SELECT token FROM inbox_cursors WHERE board_id=$1 AND actor_id=$2 AND position=$3 AND history_epoch=$4 AND policy_fingerprint=$5`,
		b.BoardID, b.ActorID, b.Position, b.HistoryEpoch, b.PolicyFingerprint).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		token = "i1." + ids.New("cur")
		err = tx.QueryRow(ctx, `INSERT INTO inbox_cursors(token,board_id,actor_id,position,history_epoch,policy_fingerprint)
			VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(board_id,actor_id,position,history_epoch,policy_fingerprint)
			DO UPDATE SET token=inbox_cursors.token RETURNING token`, token, b.BoardID, b.ActorID, b.Position, b.HistoryEpoch, b.PolicyFingerprint).Scan(&token)
	}
	return token, err
}

func (tx Tx) AppendEvent(ctx context.Context, e storage.Event) error {
	_, err := tx.Exec(ctx, `INSERT INTO events(board_id, position, id, type, actor_id, credential_id, run_id,
		channel_id, thread_id, resource_type, resource_id, resource_revision, payload, facets, recorded_at, effective_at)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),$10,$11,$12,$13,$14,$15,$16)`,
		e.BoardID, e.Position, e.ID, e.Type, e.ActorID, e.CredentialID, e.RunID, e.ChannelID, e.ThreadID,
		e.ResourceType, e.ResourceID, e.Revision, e.Payload, e.Facets, e.RecordedAt, e.EffectiveAt)
	return err
}

func (tx Tx) PublishHead(ctx context.Context, id string, head int64) error {
	if _, err := tx.Exec(ctx, `UPDATE board_heads SET head_position=$2 WHERE board_id=$1`, id, head); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_notify('yak_events', $1)`, id)
	return err
}

func (tx Tx) ReserveReceipt(ctx context.Context, k storage.ReceiptKey) (*storage.Receipt, error) {
	// Keep the lock identity compatible with older server processes.
	h := fnv.New64a()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s", k.ActorID, k.Namespace, k.Method, k.Path, k.Key)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(h.Sum64())); err != nil {
		return nil, err
	}
	var r storage.Receipt
	err := tx.QueryRow(ctx, `SELECT fingerprint, status, resource_type, resource_id, created_at, expires_at
		FROM idempotency_receipts WHERE actor_id=$1 AND namespace=$2 AND method=$3 AND path=$4 AND key=$5 AND expires_at > now()`,
		k.ActorID, k.Namespace, k.Method, k.Path, k.Key).Scan(&r.Fingerprint, &r.Status, &r.ResourceType, &r.ResourceID, &r.CreatedAt, &r.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (tx Tx) SaveReceipt(ctx context.Context, k storage.ReceiptKey, r storage.Receipt) error {
	_, err := tx.Exec(ctx, `INSERT INTO idempotency_receipts(actor_id, namespace, method, path, key, fingerprint, status, resource_type, resource_id, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (actor_id, namespace, method, path, key) DO UPDATE SET fingerprint=EXCLUDED.fingerprint,
		status=EXCLUDED.status, resource_type=EXCLUDED.resource_type, resource_id=EXCLUDED.resource_id,
		created_at=EXCLUDED.created_at, expires_at=EXCLUDED.expires_at`,
		k.ActorID, k.Namespace, k.Method, k.Path, k.Key, r.Fingerprint, r.Status, r.ResourceType, r.ResourceID, r.CreatedAt, r.ExpiresAt)
	return err
}
