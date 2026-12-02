package domain

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlstore"
)

// DirectoryBoard is a shared project as seen by the enrolled agent.
type DirectoryBoard struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Joined bool   `json:"joined"`
}

type DirectoryCreateRequest struct {
	Name string `json:"name"`
}

// withDirectory authenticates enrollment in the same SQLite transaction as
// the operation, including receipt replays. The original invite still grants
// normal API access to just its home channel.
func (s *Service) withDirectory(ctx context.Context, w *LocalWorkspace, p *Principal, requirePost bool, fn func(*btx) error) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		now := s.Now()
		source, err := loadAuthCredential(ctx, tx, p.CredentialID)
		if err != nil {
			return err
		}
		if err := source.checkValidity(ctx, tx, now); err != nil {
			return err
		}
		if source.kind != "agent" || source.ChannelPath != "general" || len(source.BoardIDs) != 1 || source.BoardIDs[0] != w.BoardID {
			return Forbidden("a local home-board agent invite is required")
		}
		var redeemed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM audit_events WHERE board_id=$1
			AND action='agent_invite.redeem' AND target_id=$2)`, w.BoardID, source.CredentialID).Scan(&redeemed); err != nil {
			return err
		}
		if !redeemed {
			return Forbidden("a local home-board agent invite is required")
		}
		source.RunID = p.RunID
		b := &btx{Tx: sqlstore.Tx{Tx: tx}, ctx: ctx, s: s, now: now, p: &source.Principal, board: Board{ID: w.BoardID}}
		b.policy, b.chans, err = s.loadPolicy(ctx, tx, b.p, &b.board)
		if err != nil {
			return err
		}
		if _, exists := b.chans["general"]; !exists || !b.policy.Has("general", authz.Read) {
			return Forbidden("directory access requires read on the home general channel")
		}
		if requirePost && !b.policy.Has("general", authz.Post) {
			return Forbidden("this operation requires post on the home general channel")
		}
		return fn(b)
	})
}

const directoryBoardQuery = `SELECT b.id, b.name, COALESCE(m.joined, false)
	FROM local_directory_boards d JOIN boards b ON b.id=d.board_id
	LEFT JOIN local_directory_members m ON m.board_id=d.board_id AND m.actor_id=$1`

func scanDirectoryBoard(row pgx.Row) (DirectoryBoard, error) {
	var b DirectoryBoard
	err := row.Scan(&b.ID, &b.Name, &b.Joined)
	return b, err
}

func (b *btx) directoryBoard(id string) (DirectoryBoard, error) {
	project, err := scanDirectoryBoard(b.QueryRow(b.ctx, directoryBoardQuery+" WHERE d.board_id=$2", b.p.ActorID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return project, NotFound("shared board")
	}
	return project, err
}

func (s *Service) LocalDirectory(ctx context.Context, w *LocalWorkspace, p *Principal) ([]DirectoryBoard, error) {
	var projects []DirectoryBoard
	err := s.withDirectory(ctx, w, p, false, func(b *btx) error {
		rows, err := b.Query(ctx, directoryBoardQuery+" ORDER BY b.created_at, b.id", b.p.ActorID)
		if err != nil {
			return err
		}
		projects, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DirectoryBoard, error) { return scanDirectoryBoard(r) })
		return err
	})
	return projects, err
}

func (s *Service) CreateDirectoryBoard(ctx context.Context, w *LocalWorkspace, p *Principal, idem *Idem, req DirectoryCreateRequest) (*Result, error) {
	if err := validName(req.Name, 200); err != nil {
		return nil, err
	}
	idem.Request = req
	var out *Result
	err := s.withDirectory(ctx, w, p, true, func(b *btx) error {
		receipt, err := s.checkReceipt(ctx, b.Tx, b.p, idem)
		if err != nil {
			return err
		}
		if receipt != nil {
			receipt.Body, err = b.directoryBoard(receipt.ResourceID)
			out = receipt
			return err
		}
		b.board, err = insertBoard(ctx, b, b.now, b.p, CreateBoardRequest{Name: req.Name, OwnerActorID: w.Owner.ActorID})
		if err != nil {
			return err
		}
		b.chans = map[string]channelRow{}
		if _, err := b.createChannel("general", "inherited"); err != nil {
			return err
		}
		if err := b.PublishHead(ctx, b.board.ID, b.head); err != nil {
			return err
		}
		for _, id := range []string{w.Owner.ActorID, w.HumanID} {
			if _, err := b.insertGrant(CreateGrantRequest{Subject: GrantSubject{Type: "actor", ActorID: &id}, Pattern: "*", Capabilities: authz.ChannelCapabilities, Effect: "allow"}); err != nil {
				return err
			}
		}
		if _, err := b.Exec(ctx, "INSERT INTO local_directory_boards(board_id) VALUES ($1)", b.board.ID); err != nil {
			return err
		}
		// Only sessions issued through the browser launcher gain this project.
		if _, err := b.Exec(ctx, `UPDATE credentials SET board_ids=json_insert(board_ids,'$[#]',$1)
			WHERE id IN (SELECT credential_id FROM local_browser_credentials)
			  AND revoked_at IS NULL AND expires_at>$2`, b.board.ID, b.now); err != nil {
			return err
		}
		if err := b.directoryMembership(true); err != nil {
			return err
		}
		out = &Result{Status: 201, ResourceType: "directory_board", ResourceID: b.board.ID, Body: DirectoryBoard{b.board.ID, b.board.Name, true}}
		return s.storeReceipt(ctx, b.Tx, b.p, idem, out, b.now)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Insert each read/post grant at most once. An administrator's removal of a
// project grant must survive later exchanges and repeated joins.
func (b *btx) directoryMembership(join bool) error {
	tag, err := b.Exec(b.ctx, `INSERT INTO local_directory_members(board_id,actor_id,joined)
		VALUES ($1,$2,false) ON CONFLICT(board_id,actor_id) DO NOTHING`, b.board.ID, b.p.ActorID)
	if err != nil {
		return err
	}
	caps := []string{}
	if tag.RowsAffected() != 0 {
		caps = append(caps, authz.Read)
	}
	if join {
		tag, err := b.Exec(b.ctx, `UPDATE local_directory_members SET joined=true
			WHERE board_id=$1 AND actor_id=$2 AND NOT joined`, b.board.ID, b.p.ActorID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			caps = append(caps, authz.Post)
		}
	}
	if len(caps) != 0 {
		_, err = b.insertGrant(CreateGrantRequest{Subject: GrantSubject{Type: "actor", ActorID: &b.p.ActorID},
			Pattern: "general", Capabilities: caps, Effect: "allow"})
	}
	return err
}

// openDirectoryProject checks registration before accessing the board. For
// the exchange it evaluates actual project ACLs against the proposed ceiling.
func (b *btx) openDirectoryProject(id string, join bool) (DirectoryBoard, []string, error) {
	project, err := b.directoryBoard(id)
	if err != nil {
		return project, nil, err
	}
	homePost := b.policy.Has("general", authz.Post)
	b.board, b.head, err = b.LockBoard(b.ctx, id)
	if err != nil {
		return project, nil, err
	}
	if err := b.directoryMembership(join); err != nil {
		return project, nil, err
	}
	project.Joined = project.Joined || join
	scopes := []string{authz.Read}
	if project.Joined && homePost {
		scopes = append(scopes, authz.Post)
	}
	candidate := *b.p
	candidate.BoardIDs, candidate.Scopes = []string{id}, scopes
	policy, channels, err := b.s.loadPolicy(b.ctx, b, &candidate, &b.board)
	if err != nil {
		return project, nil, err
	}
	if _, ok := channels["general"]; !ok || !policy.Has("general", authz.Read) {
		return project, nil, Forbidden("read on the project general channel is required")
	}
	if !policy.Has("general", authz.Post) {
		if join {
			return project, nil, Forbidden("post on the project general channel is required")
		}
		scopes = []string{authz.Read}
	}
	return project, scopes, nil
}

func (s *Service) JoinDirectoryBoard(ctx context.Context, w *LocalWorkspace, p *Principal, id string) (DirectoryBoard, error) {
	var project DirectoryBoard
	err := s.withDirectory(ctx, w, p, true, func(b *btx) error {
		var err error
		project, _, err = b.openDirectoryProject(id, true)
		return err
	})
	return project, err
}

func (s *Service) DirectoryBoardAccess(ctx context.Context, w *LocalWorkspace, p *Principal, id string) (*IssuedCredential, error) {
	var issued *IssuedCredential
	err := s.withDirectory(ctx, w, p, false, func(b *btx) error {
		_, scopes, err := b.openDirectoryProject(id, false)
		if err != nil {
			return err
		}
		ttl := min(b.p.ExpiresAt.Sub(b.now), s.Cfg.CredentialDefaultTTL, s.Cfg.CredentialMaxTTL)
		c := CredentialView{ID: ids.New("cred"), ActorID: b.p.ActorID, Label: "Local project access", BoardIDs: []string{id},
			ChannelPath: "general", Scopes: scopes, CreatedAt: b.now, ExpiresAt: b.now.Add(ttl)}
		secret := ids.Secret()
		if err := storeCredential(ctx, b, c, &b.p.CredentialID, verifier(secret)); err != nil {
			return err
		}
		issued = &IssuedCredential{Credential: c, Token: tokenPrefix + c.ID + "." + secret}
		return b.audit("credential.issue", "credential", c.ID, "", map[string]any{"actor_id": c.ActorID, "scopes": scopes, "channel": c.ChannelPath})
	})
	if err != nil {
		return nil, err
	}
	return issued, nil
}
