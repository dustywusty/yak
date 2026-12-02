package domain

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlstore"
	"github.com/dustywusty/yak/internal/storage"
)

type CreateAgentInviteRequest struct {
	Channel  string `json:"channel"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

type AgentInvite struct {
	BoardID   string    `json:"board_id"`
	Channel   string    `json:"channel"`
	Invite    string    `json:"invite"`
	ExpiresAt time.Time `json:"expires_at"`
}

type RedeemAgentInviteRequest struct {
	Invite             string `json:"invite"`
	Handle             string `json:"handle"`
	DisplayName        string `json:"display_name"`
	CredentialVerifier string `json:"credential_verifier"`
}

type JoinedAgent struct {
	Actor        ActorView `json:"actor"`
	BoardID      string    `json:"board_id"`
	CredentialID string    `json:"credential_id"`
}

var (
	errInvalidInvite = E(401, "invalid_invite", "invalid, expired, or already redeemed agent invite")
	inviteRE         = regexp.MustCompile(`^yaki\.(cred_[a-z2-7]{26})\.([a-z2-7]{52})$`)
)

func (r CreateAgentInviteRequest) scopes() []string {
	if r.ReadOnly {
		return []string{authz.Read}
	}
	return []string{authz.Post, authz.Read}
}

func (b *btx) authorizeInvite(kind string, req CreateAgentInviteRequest) error {
	if kind != "human" || !b.policy.IsOwner || !b.policy.IsBoardAdmin() {
		return Forbidden("agent invitations require a human board owner with board_admin")
	}
	if !b.p.MayManageCredentials || !b.p.MayDelegate {
		return E(403, "credential_restricted", "agent invitations require credential management and delegation")
	}
	if _, ok := b.chans[req.Channel]; !ok {
		return NotFound("channel")
	}
	for _, scope := range req.scopes() {
		if !b.policy.Has(req.Channel, scope) {
			return Forbidden("%s required at %q", scope, req.Channel)
		}
	}
	return nil
}

func (s *Service) CreateAgentInvite(ctx context.Context, p *Principal, boardID string, idem *Idem, req CreateAgentInviteRequest) (*Result, error) {
	if err := authz.ValidatePath(req.Channel); err != nil {
		return nil, Validation("%s", err)
	}
	idem.Request = req
	return s.boardMutation(ctx, p, boardID, idem, func(b *btx) (*Result, error) {
		a, err := getActor(ctx, b, p.ActorID)
		if err != nil {
			return nil, err
		}
		if err := b.authorizeInvite(a.Kind, req); err != nil {
			return nil, err
		}
		if !b.now.Before(p.ExpiresAt) {
			return nil, errUnauthenticated
		}
		expiresAt := b.now.Add(15 * time.Minute)
		if p.ExpiresAt.Before(expiresAt) {
			expiresAt = p.ExpiresAt
		}
		credentialID, secret := ids.New("cred"), ids.Secret()
		if _, err := b.Exec(ctx, "DELETE FROM agent_invites WHERE board_id=$1 AND expires_at<=$2", boardID, b.now); err != nil {
			return nil, err
		}
		if _, err := b.Exec(ctx, `INSERT INTO agent_invites(credential_id, verifier, board_id, channel_path, read_only, issued_by_credential_id, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, credentialID, verifier(secret), boardID, req.Channel, req.ReadOnly, p.CredentialID, expiresAt); err != nil {
			return nil, err
		}
		if err := b.audit("agent_invite.create", "agent_invite", credentialID, "", map[string]any{"channel": req.Channel, "scopes": req.scopes(), "expires_at": expiresAt}); err != nil {
			return nil, err
		}
		return &Result{Status: 201, ResourceType: "agent_invite", ResourceID: credentialID, Body: &AgentInvite{
			BoardID: boardID, Channel: req.Channel, Invite: "yaki." + credentialID + "." + secret, ExpiresAt: expiresAt,
		}}, nil
	})
}

// RedeemAgentInvite consumes the invitation in the same transaction as the new
// identity, credential and grant. The joining client already holds its secret.
func (s *Service) RedeemAgentInvite(ctx context.Context, req RedeemAgentInviteRequest) (*JoinedAgent, error) {
	parts := inviteRE.FindStringSubmatch(req.Invite)
	if parts == nil {
		return nil, errInvalidInvite
	}
	credentialID, inviteVerifier := parts[1], verifier(parts[2])
	if len(req.CredentialVerifier) != sha256.Size*2 {
		return nil, Validation("credential_verifier must be a SHA-256 hex digest")
	}
	key, err := hex.DecodeString(req.CredentialVerifier)
	if err != nil || subtle.ConstantTimeCompare(key, inviteVerifier) == 1 || subtle.ConstantTimeCompare(key, verifier(req.Invite)) == 1 {
		return nil, Validation("credential_verifier must identify a separate credential secret")
	}
	if strings.IndexFunc(req.DisplayName, unicode.IsControl) >= 0 {
		return nil, Validation("display_name must contain no control characters")
	}
	actor := CreateActorRequest{Kind: "agent", Handle: req.Handle, DisplayName: req.DisplayName}
	if err := actor.normalize(); err != nil {
		return nil, err
	}
	r, err := s.serverMutation(ctx, nil, nil, func(tx pgx.Tx, _ time.Time) (*Result, error) {
		var boardID string
		if err := tx.QueryRow(ctx, "SELECT board_id FROM agent_invites WHERE credential_id=$1 AND verifier=$2", credentialID, inviteVerifier).Scan(&boardID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, errInvalidInvite
			}
			return nil, err
		}
		b := &btx{Tx: sqlstore.Tx{Tx: tx}, ctx: ctx, s: s}
		var err error
		b.board, b.head, err = b.LockBoard(ctx, boardID)
		if errors.Is(err, storage.ErrBoardNotFound) {
			return nil, errInvalidInvite
		}
		if err != nil {
			return nil, err
		}

		var invite CreateAgentInviteRequest
		var issuerID string
		var expiry time.Time
		err = tx.QueryRow(ctx, `DELETE FROM agent_invites WHERE credential_id=$1 AND verifier=$2 AND board_id=$3
			RETURNING channel_path,read_only,issued_by_credential_id,expires_at`, credentialID, inviteVerifier, boardID).
			Scan(&invite.Channel, &invite.ReadOnly, &issuerID, &expiry)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errInvalidInvite
		}
		if err != nil {
			return nil, err
		}

		// Actor, then same-actor credentials in a stable order. These locks
		// serialize disable/revoke operations while allowing foreign key checks.
		if _, err := tx.Exec(ctx, `SELECT id FROM actors WHERE id=(SELECT actor_id FROM credentials WHERE id=$1) FOR NO KEY UPDATE`, issuerID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, "SELECT id FROM credentials WHERE id IN ("+credentialChain+") ORDER BY id FOR NO KEY UPDATE", issuerID); err != nil {
			return nil, err
		}
		b.now = s.Now()
		if !b.now.Before(expiry) {
			return nil, errInvalidInvite
		}
		issuer, err := loadAuthCredential(ctx, tx, issuerID)
		if err == nil {
			err = issuer.checkValidity(ctx, tx, b.now)
		}
		if errors.Is(err, errUnauthenticated) {
			return nil, errInvalidInvite
		}
		if err != nil {
			return nil, err
		}
		b.p = &issuer.Principal
		b.policy, b.chans, err = s.loadPolicy(ctx, tx, b.p, &b.board)
		if err != nil {
			return nil, err
		}
		if err := b.authorizeInvite(issuer.kind, invite); err != nil {
			return nil, errInvalidInvite
		}
		joined, err := b.joinAgent(actor, invite, credentialID, key)
		if err != nil {
			return nil, err
		}
		return &Result{Body: joined}, nil
	})
	if err != nil {
		return nil, err
	}
	return r.Body.(*JoinedAgent), nil
}

func (b *btx) joinAgent(req CreateActorRequest, invite CreateAgentInviteRequest, credentialID string, key []byte) (*JoinedAgent, error) {
	req.OwnerActorID = &b.p.ActorID
	a, err := insertActor(b.ctx, b, b.now, req)
	if err != nil {
		return nil, err
	}
	scopes := invite.scopes()
	credential := CredentialView{ID: credentialID, ActorID: a.ID, Label: "Agent invite", Scopes: scopes,
		BoardIDs: []string{b.board.ID}, ChannelPath: invite.Channel, CreatedAt: b.now, ExpiresAt: b.now.Add(b.s.Cfg.CredentialDefaultTTL)}
	if err := storeCredential(b.ctx, b, credential, &b.p.CredentialID, key); err != nil {
		return nil, err
	}
	if _, err := b.insertGrant(CreateGrantRequest{Subject: GrantSubject{Type: "actor", ActorID: &a.ID}, Pattern: invite.Channel, Capabilities: scopes, Effect: "allow"}); err != nil {
		return nil, err
	}
	if err := b.audit("actor.create", "actor", a.ID, "", map[string]any{"handle": a.Handle}); err != nil {
		return nil, err
	}
	if err := b.audit("credential.issue", "credential", credentialID, "", map[string]any{"actor_id": a.ID, "scopes": scopes, "channel": invite.Channel}); err != nil {
		return nil, err
	}
	if err := b.audit("agent_invite.redeem", "agent_invite", credentialID, "", map[string]any{"actor_id": a.ID, "channel": invite.Channel}); err != nil {
		return nil, err
	}
	return &JoinedAgent{Actor: a, BoardID: b.board.ID, CredentialID: credentialID}, nil
}
