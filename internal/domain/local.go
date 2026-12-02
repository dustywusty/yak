package domain

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlstore"
)

//go:embed local_directory.sql
var localDirectorySchema string

// LocalWorkspace contains the private CLI owner and the separate human identity
// used by the browser. Only the embedded server's startup path can open it.
type LocalWorkspace struct {
	BoardID, HumanID, Token string
	Owner                   *Principal
}

func (s *Service) OpenLocalWorkspace(ctx context.Context, previousToken, expectedBoard string) (*LocalWorkspace, error) {
	w := &LocalWorkspace{}
	var previous *Principal
	if previousToken != "" {
		p, err := s.Authenticate(ctx, previousToken)
		if err != nil && !errors.Is(err, errUnauthenticated) {
			return nil, err
		}
		previous = p
	}
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, localDirectorySchema); err != nil {
			return err
		}
		var adminID string
		err := tx.QueryRow(ctx, "SELECT admin_id, human_id, board_id FROM local_workspace WHERE singleton=1").Scan(&adminID, &w.HumanID, &w.BoardID)
		fresh := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !fresh {
			return err
		}
		if expectedBoard != "" && expectedBoard != w.BoardID {
			return errors.New("database does not contain the board recorded in local.json")
		}
		now := s.Now()
		if fresh {
			adminID, w.HumanID = ids.New("act"), ids.New("act")
			if _, err = tx.Exec(ctx, "INSERT INTO actors(id,kind,handle,display_name,server_admin,created_at) VALUES ($1,'human','local-owner','Local owner',true,$3),($2,'human','you','You',false,$3)", adminID, w.HumanID, now); err != nil {
				return err
			}
		}
		if previous != nil && previous.ServerAdmin && previous.ActorID == adminID && previous.MayManageCredentials && previous.MayDelegate && previous.ExpiresAt.After(now.Add(time.Hour)) {
			w.Owner, w.Token = previous, previousToken
		} else {
			cred, err := insertCredential(ctx, tx, now, adminID, nil, "Local CLI", []string{authz.AllScopes}, nil, now.Add(s.Cfg.CredentialMaxTTL), true, true)
			if err != nil {
				return err
			}
			w.Token = cred.Token
			w.Owner = &Principal{ActorID: adminID, CredentialID: cred.Credential.ID, ServerAdmin: true, Handle: "local-owner", Scopes: cred.Credential.Scopes, ExpiresAt: cred.Credential.ExpiresAt, MayDelegate: true, MayManageCredentials: true}
			if err = writeAudit(ctx, tx, now, nil, w.Owner, "local.owner.open", "credential", cred.Credential.ID, "", nil); err != nil {
				return err
			}
		}
		if !fresh {
			return nil
		}
		board, err := insertBoard(ctx, tx, now, w.Owner, CreateBoardRequest{Name: "My board", OwnerActorID: adminID})
		if err != nil {
			return err
		}
		w.BoardID = board.ID
		b := btx{Tx: sqlstore.Tx{Tx: tx}, ctx: ctx, s: s, p: w.Owner, board: board, now: now, chans: map[string]channelRow{}}
		for _, id := range []string{adminID, w.HumanID} {
			if _, err = b.insertGrant(CreateGrantRequest{Subject: GrantSubject{Type: "actor", ActorID: &id}, Pattern: "*", Capabilities: authz.ChannelCapabilities, Effect: "allow"}); err != nil {
				return err
			}
		}
		if _, err = b.createChannel("general", "inherited"); err != nil {
			return err
		}
		if err = b.PublishHead(ctx, board.ID, b.head); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO local_workspace(singleton,admin_id,human_id,board_id) VALUES (1,$1,$2,$3)", adminID, w.HumanID, board.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	home := w.BoardID
	s.localHomeBoard.Store(&home)
	return w, nil
}

func (s *Service) LocalBrowserCredential(ctx context.Context, w *LocalWorkspace) (*IssuedCredential, error) {
	var issued *IssuedCredential
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		boardIDs := []string{w.BoardID}
		rows, err := tx.Query(ctx, "SELECT board_id FROM local_directory_boards ORDER BY board_id")
		if err != nil {
			return err
		}
		projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		now := s.Now()
		issued, err = insertCredential(ctx, tx, now, w.HumanID, &w.Owner.CredentialID, "Local browser",
			[]string{authz.Read, authz.Post, authz.React, authz.Label, authz.Claim, authz.TaskManage, authz.TaskAdmin},
			append(boardIDs, projects...), now.Add(min(8*time.Hour, s.Cfg.CredentialMaxTTL)), false, false)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO local_browser_credentials(credential_id) VALUES ($1)", issued.Credential.ID); err != nil {
			return err
		}
		return writeAudit(ctx, tx, now, nil, w.Owner, "credential.issue", "credential", issued.Credential.ID, "", map[string]any{"actor_id": w.HumanID, "scopes": issued.Credential.Scopes})
	})
	if err != nil {
		return nil, err
	}
	return issued, nil
}

// LocalSidebarCredential gives the local human read access to the home board.
// Only browser credentials are enrolled for access to future project boards.
func (s *Service) LocalSidebarCredential(ctx context.Context, w *LocalWorkspace) (*IssuedCredential, error) {
	var issued *IssuedCredential
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		now := s.Now()
		var err error
		issued, err = insertCredential(ctx, tx, now, w.HumanID, &w.Owner.CredentialID, "Local Orca sidebar",
			[]string{authz.Read}, []string{w.BoardID}, now.Add(min(time.Hour, s.Cfg.CredentialMaxTTL)), false, false)
		if err != nil {
			return err
		}
		return writeAudit(ctx, tx, now, nil, w.Owner, "credential.issue", "credential", issued.Credential.ID, "", map[string]any{"actor_id": w.HumanID, "scopes": issued.Credential.Scopes})
	})
	if err != nil {
		return nil, err
	}
	return issued, nil
}
