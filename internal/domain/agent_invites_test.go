package domain_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/events"
	"github.com/dustywusty/yak/internal/ids"
)

func inviteFixture(t *testing.T) *p2 {
	t.Helper()
	x := setupP2(t)
	for _, path := range []string{"work", "other", "work/sub"} {
		if _, err := x.svc.CreateChannel(t.Context(), x.admin, x.board, x.key(), domain.CreateChannelRequest{Path: path}); err != nil {
			t.Fatal(err)
		}
	}
	return x
}

func inviteFor(t *testing.T, x *p2, issuer *domain.Principal, readOnly bool) *domain.AgentInvite {
	t.Helper()
	r, err := x.svc.CreateAgentInvite(t.Context(), issuer, x.board, x.key(), domain.CreateAgentInviteRequest{Channel: "work", ReadOnly: readOnly})
	if err != nil {
		t.Fatal(err)
	}
	return r.Body.(*domain.AgentInvite)
}

func joinRequest(invite string) (domain.RedeemAgentInviteRequest, string) {
	secret := ids.Secret()
	digest := sha256.Sum256([]byte(secret))
	return domain.RedeemAgentInviteRequest{Invite: invite, Handle: ids.New("agent"), CredentialVerifier: hex.EncodeToString(digest[:])}, secret
}

func ownerCredential(t *testing.T, x *p2, req domain.CreateCredentialRequest) *domain.Principal {
	t.Helper()
	r, err := x.svc.CreateCredential(t.Context(), x.admin, x.key(), req)
	if err != nil {
		t.Fatal(err)
	}
	p, err := x.svc.Authenticate(t.Context(), r.Body.(*domain.IssuedCredential).Token)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgentInviteJoinChannelCeiling(t *testing.T) {
	for _, readOnly := range []bool{true, false} {
		t.Run(fmt.Sprintf("read_only_%v", readOnly), func(t *testing.T) {
			ctx := t.Context()
			x := inviteFixture(t)
			invite := inviteFor(t, x, x.admin, readOnly)
			if invite.Channel != "work" || invite.BoardID != x.board {
				t.Fatal("wrong invitation target")
			}
			parts := strings.Split(invite.Invite, ".")
			if len(parts) != 3 || parts[0] != "yaki" || !strings.HasPrefix(parts[1], "cred_") {
				t.Fatal("invalid invitation encoding")
			}
			req, secret := joinRequest(invite.Invite)
			req.Handle = strings.ToUpper(req.Handle)
			r, err := x.svc.RedeemAgentInvite(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if r.Actor.Handle != strings.ToLower(req.Handle) || r.Actor.DisplayName != r.Actor.Handle || r.Actor.Kind != "agent" || r.Actor.ServerAdmin || r.CredentialID != parts[1] || r.BoardID != x.board {
				t.Fatal("unexpected joined identity")
			}
			p, err := x.svc.Authenticate(ctx, "yak."+r.CredentialID+"."+secret)
			if err != nil {
				t.Fatal(err)
			}
			if p.MayManageCredentials || p.MayDelegate || p.ServerAdmin || !slices.Equal(p.BoardIDs, []string{x.board}) || p.ActorID != r.Actor.ID {
				t.Fatal("unexpected issued credential")
			}
			if _, err := x.svc.Authenticate(ctx, "yak."+r.CredentialID+"."+parts[2]); code(err) != "unauthenticated" {
				t.Fatalf("invite used as credential: %v", err)
			}
			// A later wildcard grant cannot broaden the original channel or scope ceiling.
			if _, err := x.svc.CreateGrant(ctx, x.admin, x.board, x.key(), domain.CreateGrantRequest{Subject: domain.GrantSubject{Type: "any_actor"}, Pattern: "*", Capabilities: []string{"read", "post", "label", "board_admin"}}); err != nil {
				t.Fatal(err)
			}
			channels, _, err := x.svc.ListChannels(ctx, p, x.board, domain.PageRequest{Limit: 20})
			if err != nil || len(channels) != 1 || channels[0].Path != "work" {
				t.Fatalf("visible channels: %v %v", channels, err)
			}
			caps := channels[0].CallerCaps
			if !slices.Contains(caps, authz.Read) || slices.Contains(caps, authz.Post) == readOnly || slices.Contains(caps, authz.Label) {
				t.Fatalf("caps: %v", caps)
			}
			for _, path := range []string{"work", "other", "work/sub"} {
				thread := domain.CreateThreadRequest{Channel: path, Title: path, Text: "message in " + path}
				_, err := x.svc.CreateThread(ctx, p, x.board, x.key(), thread)
				if (err == nil) != (path == "work" && !readOnly) {
					t.Fatalf("post permission for %s: %v", path, err)
				}
			}
			readable, err := x.svc.ReadEvents(ctx, p, x.board, domain.ReadEventsRequest{Limit: 100})
			if err != nil || len(readable.Events) == 0 {
				t.Fatalf("readable events: %v", err)
			}
			for _, ev := range readable.Events {
				if ev.ChannelID == nil || *ev.ChannelID != channels[0].ID {
					t.Fatal("event from another channel")
				}
			}
			hidden, err := x.svc.CreateThread(ctx, x.admin, x.board, x.key(), domain.CreateThreadRequest{Channel: "other", Title: "private", Text: "hidden"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := x.svc.GetThread(ctx, p, x.board, hidden.ResourceID); code(err) != "not_found" {
				t.Fatalf("get sibling thread: %v", err)
			}
			listed, err := x.svc.ListThreads(ctx, p, x.board, events.Filter{Channel: "other"}, "", 0, 20)
			if err != nil || len(listed.Threads) != 0 {
				t.Fatalf("listed sibling threads: %v", err)
			}
			snapshot, err := x.svc.CreateSnapshot(ctx, p, x.board, events.Filter{Channel: "other"})
			if err != nil || snapshot.ItemCount != 0 {
				t.Fatalf("snapshot of sibling channel: %v", err)
			}
			if _, err := x.svc.RedeemAgentInvite(ctx, req); code(err) != "invalid_invite" {
				t.Fatalf("reused invite: %v", err)
			}
			var stored []byte
			if err := x.svc.DB.QueryRow(ctx, "SELECT verifier FROM credentials WHERE id=$1", r.CredentialID).Scan(&stored); err != nil || hex.EncodeToString(stored) != req.CredentialVerifier {
				t.Fatalf("stored verifier mismatch: %v", err)
			}
			audit, _, err := x.svc.ListAudit(ctx, x.admin, x.board, domain.PageRequest{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			wire := stringJSON(audit)
			for _, banned := range []string{parts[2], secret, req.CredentialVerifier} {
				if strings.Contains(wire, banned) {
					t.Fatal("secret in audit")
				}
			}
			for _, action := range []string{"agent_invite.create", "agent_invite.redeem", "credential.issue", "grant.create", "actor.create"} {
				if !strings.Contains(wire, action) {
					t.Errorf("missing audit action %q", action)
				}
			}
		})
	}
}

func TestAgentInviteFailedJoinPreservesInvite(t *testing.T) {
	x := inviteFixture(t)
	ctx := t.Context()
	issueReq := domain.CreateAgentInviteRequest{Channel: "work"}
	key := x.key()
	r, err := x.svc.CreateAgentInvite(ctx, x.admin, x.board, key, issueReq)
	if err != nil {
		t.Fatal(err)
	}
	i := r.Body.(*domain.AgentInvite)
	replay, err := x.svc.CreateAgentInvite(ctx, x.admin, x.board, key, issueReq)
	if err != nil || !replay.Replayed || replay.Body != nil {
		t.Fatalf("unexpected receipt: %+v %v", replay, err)
	}
	req, _ := joinRequest(i.Invite)
	parts := strings.Split(i.Invite, ".")
	for _, tc := range []struct {
		name, want string
		patch      func(*domain.RedeemAgentInviteRequest)
	}{
		{"wrong secret", "invalid_invite", func(r *domain.RedeemAgentInviteRequest) { r.Invite = parts[0] + "." + parts[1] + "." + ids.Secret() }},
		{"extra part", "invalid_invite", func(r *domain.RedeemAgentInviteRequest) { r.Invite += ".another" }},
		{"control character in name", "validation_failed", func(r *domain.RedeemAgentInviteRequest) { r.DisplayName = "Sky\nWriter" }},
		{"bad verifier", "validation_failed", func(r *domain.RedeemAgentInviteRequest) { r.CredentialVerifier = "invalid" }},
		{"invite secret as verifier", "validation_failed", func(r *domain.RedeemAgentInviteRequest) {
			r.CredentialVerifier = fmt.Sprintf("%x", sha256.Sum256([]byte(parts[2])))
		}},
		{"collision", "already_exists", func(r *domain.RedeemAgentInviteRequest) { r.Handle = strings.TrimPrefix(x.admin.ActorID, "act_") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := req
			tc.patch(&bad)
			if _, err := x.svc.RedeemAgentInvite(ctx, bad); code(err) != tc.want {
				t.Fatalf("want %s, got %v", tc.want, err)
			}
		})
	}
	if _, err := x.svc.RedeemAgentInvite(ctx, req); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestAgentInviteSingleWinner(t *testing.T) {
	x := inviteFixture(t)
	i := inviteFor(t, x, x.admin, false)
	results := make(chan error, 12)
	for range cap(results) {
		go func() {
			req, _ := joinRequest(i.Invite)
			_, err := x.svc.RedeemAgentInvite(t.Context(), req)
			results <- err
		}()
	}
	wins := 0
	for range cap(results) {
		switch err := <-results; code(err) {
		case "":
			wins++
		case "invalid_invite":
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("join race had %d winners", wins)
	}
}

func TestAgentInviteRequiresOwnerAuthority(t *testing.T) {
	x := inviteFixture(t)
	ctx := t.Context()
	for _, channel := range []string{"*", "work/*", "missing"} {
		if _, err := x.svc.CreateAgentInvite(ctx, x.admin, x.board, x.key(), domain.CreateAgentInviteRequest{Channel: channel}); err == nil {
			t.Errorf("accepted non-existent or wildcard channel %q", channel)
		}
	}
	no := false
	for _, req := range []domain.CreateCredentialRequest{
		{Scopes: []string{"*"}, MayDelegate: &no}, {Scopes: []string{"*"}, MayManageCredentials: &no},
		{Scopes: []string{"*"}, BoardIDs: []string{"another_board"}},
		{Scopes: []string{"read", "post"}}, {Scopes: []string{"board_admin", "read"}},
	} {
		p := ownerCredential(t, x, req)
		if _, err := x.svc.CreateAgentInvite(ctx, p, x.board, x.key(), domain.CreateAgentInviteRequest{Channel: "work"}); err == nil {
			t.Fatal("restricted owner invited another agent")
		}
	}
	outsider := x.actor("*", "board_admin", "read", "post")
	if _, err := x.svc.CreateAgentInvite(ctx, outsider, x.board, x.key(), domain.CreateAgentInviteRequest{Channel: "work"}); err == nil {
		t.Fatal("non-owner invited agent")
	}
	if _, err := x.svc.DB.Exec(ctx, `UPDATE actors SET kind='agent' WHERE id=$1`, x.admin.ActorID); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.CreateAgentInvite(ctx, x.admin, x.board, x.key(), domain.CreateAgentInviteRequest{Channel: "work"}); err == nil {
		t.Fatal("agent owner invited agent")
	}
}

func TestAgentInviteRechecksAuthorityAndExpiry(t *testing.T) {
	for _, cause := range []string{"issuer revoked", "ancestor revoked", "lost channel grant", "issuer disabled", "owner changed", "invite expired"} {
		t.Run(cause, func(t *testing.T) {
			x := inviteFixture(t)
			ctx := t.Context()
			issuer := ownerCredential(t, x, domain.CreateCredentialRequest{Scopes: []string{"*"}, ExpiresInSeconds: 300})
			i := inviteFor(t, x, issuer, false)
			if !i.ExpiresAt.Equal(issuer.ExpiresAt) {
				t.Fatalf("invite exceeds issuer expiry: %v vs %v", i.ExpiresAt, issuer.ExpiresAt)
			}
			switch cause {
			case "issuer revoked", "ancestor revoked":
				id := issuer.CredentialID
				if cause == "ancestor revoked" {
					id = x.admin.CredentialID
				}
				if _, err := x.svc.RevokeCredential(ctx, x.admin, id); err != nil {
					t.Fatal(err)
				}
			case "lost channel grant":
				if _, err := x.svc.CreateGrant(ctx, x.admin, x.board, x.key(), domain.CreateGrantRequest{Effect: "deny", Subject: domain.GrantSubject{Type: "actor", ActorID: &x.admin.ActorID}, Pattern: "work", Capabilities: []string{"post"}}); err != nil {
					t.Fatal(err)
				}
			case "owner changed":
				other := x.actor("*", "board_admin", "post", "read")
				if _, err := x.svc.DB.Exec(ctx, "UPDATE boards SET owner_actor_id=$2 WHERE id=$1", x.board, other.ActorID); err != nil {
					t.Fatal(err)
				}
			case "issuer disabled":
				if _, err := x.svc.DB.Exec(ctx, "UPDATE actors SET disabled_at=$2 WHERE id=$1", x.admin.ActorID, x.svc.Now()); err != nil {
					t.Fatal(err)
				}
			case "invite expired":
				i = inviteFor(t, x, x.admin, false)
				if delta := i.ExpiresAt.Sub(x.svc.Now()); delta < 14*time.Minute || delta > 15*time.Minute {
					t.Fatalf("invite TTL: %v", delta)
				}
				x.svc.Now = func() time.Time { return i.ExpiresAt }
			}
			req, _ := joinRequest(i.Invite)
			if _, err := x.svc.RedeemAgentInvite(ctx, req); code(err) != "invalid_invite" {
				t.Fatalf("stale authorization accepted or wrong error: %v", err)
			}
		})
	}
}

func TestAgentInviteHumanOwnerWithoutServerAdmin(t *testing.T) {
	ctx := t.Context()
	x := inviteFixture(t)
	r, err := x.svc.CreateActor(ctx, x.admin, x.key(), domain.CreateActorRequest{Kind: "human", Handle: ids.New("owner")})
	if err != nil {
		t.Fatal(err)
	}
	ownerID := r.ResourceID
	p := ownerCredential(t, x, domain.CreateCredentialRequest{ActorID: ownerID, Scopes: []string{"board_admin", "read"}, BoardIDs: []string{x.board}})
	if p.ServerAdmin {
		t.Fatal("expected a non-server-admin credential")
	}
	if _, err := x.svc.DB.Exec(ctx, "UPDATE boards SET owner_actor_id=$2 WHERE id=$1", x.board, ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.CreateAgentInvite(ctx, p, x.board, x.key(), domain.CreateAgentInviteRequest{Channel: "work", ReadOnly: true}); code(err) != "forbidden" {
		t.Fatalf("owner without content permission: %v", err)
	}
	if _, err := x.svc.CreateGrant(ctx, p, x.board, x.key(), domain.CreateGrantRequest{Subject: domain.GrantSubject{Type: "actor", ActorID: &ownerID}, Pattern: "work", Capabilities: []string{"read"}}); err != nil {
		t.Fatal(err)
	}
	i := inviteFor(t, x, p, true)
	req, _ := joinRequest(i.Invite)
	if _, err := x.svc.RedeemAgentInvite(ctx, req); err != nil {
		t.Fatal(err)
	}
}
