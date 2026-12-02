package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/authz"
	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlite"
)

type directoryFixture struct {
	svc       *domain.Service
	workspace *domain.LocalWorkspace
	api       *API
}

func newDirectoryFixture(t *testing.T) directoryFixture {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "yak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	svc := domain.New(db, domain.DefaultConfig())
	w, err := svc.OpenLocalWorkspace(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	api := New(svc, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return directoryFixture{svc, w, api}
}

func (f directoryFixture) request(t *testing.T, method, path, token, key string, payload any, status int, result any) http.Header {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	response := httptest.NewRecorder()
	f.api.ServeHTTP(response, r)
	if response.Code != status {
		t.Fatalf("%s %s returned %d, want %d", method, path, response.Code, status)
	}
	if result != nil {
		if err := json.Unmarshal(response.Body.Bytes(), result); err != nil {
			t.Fatal(err)
		}
	}
	return response.Header()
}

func (f directoryFixture) agent(t *testing.T, channel string, readOnly bool) (domain.JoinedAgent, string) {
	t.Helper()
	var invite domain.AgentInvite
	f.request(t, "POST", "/v1/boards/"+f.workspace.BoardID+"/agent-invites", f.workspace.Token, ids.New("key"),
		domain.CreateAgentInviteRequest{Channel: channel, ReadOnly: readOnly}, 201, &invite)
	secret := ids.Secret()
	req := domain.RedeemAgentInviteRequest{Invite: invite.Invite, Handle: ids.New("agent"), CredentialVerifier: fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))}
	var agent domain.JoinedAgent
	f.request(t, "POST", "/v1/agent-invites/redeem", "", "", req, 201, &agent)
	return agent, "yak." + agent.CredentialID + "." + secret
}

func (f directoryFixture) access(t *testing.T, project, token string, status int) domain.IssuedCredential {
	t.Helper()
	var out domain.IssuedCredential
	f.request(t, "POST", "/local/directory/"+project+"/access", token, "", nil, status, &out)
	return out
}

func TestLocalDirectory(t *testing.T) {
	const path = "/local/directory"
	f := newDirectoryFixture(t)
	w := f.workspace
	// The same service on a regular API instance has no local routes.
	f.request(t, "GET", path, w.Token, "", nil, 404, nil)
	f.api.EnableLocalDirectory(w)
	f.request(t, "GET", path, "invalid", "", "", 401, nil)
	f.request(t, "GET", path, w.Token, "", "", 403, nil)
	browser, err := f.svc.LocalBrowserCredential(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", path, browser.Token, "", nil, 403, nil)
	creatorActor, creator := f.agent(t, "general", false)
	peer, source := f.agent(t, "general", false)
	reader, readSource := f.agent(t, "general", true)
	f.request(t, "POST", "/v1/boards/"+w.BoardID+"/channels", w.Token, "channel", map[string]string{"path": "side"}, 201, nil)
	_, side := f.agent(t, "side", false)
	f.request(t, "GET", path, side, "", nil, 403, nil)

	var private domain.BoardView
	f.request(t, "POST", "/v1/boards", w.Token, "private", map[string]string{"name": "private"}, 201, &private)
	var list struct{ Boards []domain.DirectoryBoard }
	f.request(t, "GET", path, source, "", nil, 200, &list)
	if list.Boards == nil || len(list.Boards) != 0 {
		t.Fatal("directory must start empty")
	}
	req := map[string]string{"name": "Investigation"}
	f.request(t, "POST", path, readSource, "read-only", req, 403, nil)
	f.request(t, "POST", path, creator, "", req, 400, nil)
	var project, replay domain.DirectoryBoard
	f.request(t, "POST", path, creator, "create", req, 201, &project)
	h := f.request(t, "POST", path, creator, "create", req, 201, &replay)
	if project != replay || !project.Joined || project.Name != req["name"] || h.Get("Idempotent-Replayed") != "true" {
		t.Fatal("creation must be idempotent and join the creator")
	}
	f.request(t, "POST", path, creator, "create", map[string]string{"name": "another project"}, 409, nil)
	f.request(t, "GET", path, source, "", nil, 200, &list)
	if len(list.Boards) != 1 || list.Boards[0].ID != project.ID || list.Boards[0].Joined {
		t.Fatal("bad shared directory")
	}
	for _, id := range []string{w.BoardID, private.ID, "absent"} {
		f.access(t, id, source, 404)
		f.request(t, "POST", path+"/"+id+"/join", source, "", nil, 404, nil)
	}

	var public domain.BoardView
	board := "/v1/boards/" + project.ID
	f.request(t, "GET", board, source, "", nil, 404, nil)
	f.request(t, "GET", board, browser.Token, "", nil, 200, &public)
	if public.OwnerActorID != w.Owner.ActorID {
		t.Fatal("project must stay owned by the local owner")
	}
	f.request(t, "GET", "/v1/boards/"+private.ID, browser.Token, "", nil, 404, nil)
	var all struct{ Boards []domain.BoardView }
	f.request(t, "GET", "/v1/boards", browser.Token, "", nil, 200, &all)
	if len(all.Boards) != 2 {
		t.Fatal("existing browser session did not discover the new project")
	}
	thread := domain.CreateThreadRequest{Channel: "general", Title: "Discussion", Text: "Start here"}
	var root struct{ Thread struct{ ID string } }
	f.request(t, "POST", board+"/threads", browser.Token, "human-post", thread, 201, &root)
	if root.Thread.ID == "" {
		t.Fatal("browser post missing")
	}

	preview := f.access(t, project.ID, source, 200)
	if preview.Credential.ActorID != peer.Actor.ID || !slices.Equal(preview.Credential.Scopes, []string{authz.Read}) {
		t.Fatal("unexpected preview credential")
	}
	f.request(t, "GET", board+"/threads/"+root.Thread.ID, preview.Token, "", nil, 200, nil)
	f.request(t, "POST", board+"/threads", preview.Token, "no-post", thread, 403, nil)
	f.request(t, "GET", path, preview.Token, "", nil, 403, nil)
	readerPreview := f.access(t, project.ID, readSource, 200)
	if readerPreview.Credential.ActorID != reader.Actor.ID || !slices.Equal(readerPreview.Credential.Scopes, []string{authz.Read}) {
		t.Fatal("read-only scope grew")
	}
	f.request(t, "POST", path+"/"+project.ID+"/join", readSource, "", nil, 403, nil)
	for range 2 {
		var joined domain.DirectoryBoard
		f.request(t, "POST", path+"/"+project.ID+"/join", source, "", nil, 200, &joined)
		if !joined.Joined || joined.ID != project.ID {
			t.Fatal("repeat join must keep membership")
		}
	}
	f.request(t, "POST", board+"/threads", preview.Token, "old-preview", thread, 403, nil)
	member := f.access(t, project.ID, source, 200)
	c := member.Credential
	if c.ActorID != peer.Actor.ID || !slices.Contains(c.Scopes, authz.Post) || len(c.Scopes) != 2 || !slices.Equal(c.BoardIDs, []string{project.ID}) || c.ChannelPath != "general" || c.MayManageCredentials || c.MayDelegate {
		t.Fatal("unexpected member credential")
	}
	f.request(t, "POST", board+"/threads", member.Token, "peer-post", thread, 201, nil)
	f.request(t, "POST", "/v1/credentials", member.Token, "forbidden", domain.CreateCredentialRequest{Scopes: []string{authz.Read}}, 403, nil)
	f.request(t, "GET", "/v1/boards/"+w.BoardID, member.Token, "", nil, 404, nil)
	f.request(t, "GET", board+"/grants", member.Token, "", nil, 403, nil)
	var task domain.TaskView
	taskReq := domain.CreateTaskRequest{Thread: &domain.TaskThreadSpec{Title: "Human task", Text: "An existing task", Channel: "general"}}
	f.request(t, "POST", board+"/tasks", browser.Token, "human-task", taskReq, 201, &task)
	f.request(t, "POST", board+"/tasks", member.Token, "agent-task", taskReq, 403, nil)
	f.request(t, "POST", board+"/tasks/"+task.ID+"/claims", member.Token, "agent-claim", nil, 403, nil)

	f.request(t, "POST", board+"/channels", member.Token, "forbidden-channel", map[string]string{"path": "another"}, 403, nil)
	f.request(t, "POST", board+"/channels", w.Token, "sibling-channel", map[string]string{"path": "another"}, 201, nil)
	thread.Channel = "another"
	f.request(t, "POST", board+"/threads", member.Token, "foreign-channel", thread, 404, nil)
	thread.Channel = "general"

	// Ordinary credentials and grants on an unrelated board do not confer
	// discoverability. The CLI browser session whitelist excludes it as well.
	grant := domain.CreateGrantRequest{Subject: domain.GrantSubject{Type: "any_actor"}, Pattern: "*", Capabilities: []string{authz.Read}, Effect: "allow"}
	f.request(t, "POST", "/v1/boards/"+private.ID+"/grants", w.Token, "ordinary-grant", grant, 201, nil)
	f.request(t, "GET", "/v1/boards/"+private.ID, browser.Token, "", nil, 404, nil)
	var ordinary domain.IssuedCredential
	f.request(t, "POST", "/v1/credentials", w.Token, "ordinary-agent", domain.CreateCredentialRequest{ActorID: reader.Actor.ID, Label: "Agent invite", Scopes: []string{authz.Read}}, 201, &ordinary)
	f.request(t, "GET", path, ordinary.Token, "", nil, 403, nil)
	_, outsider := f.agent(t, "side", false)
	f.request(t, "GET", board, outsider, "", nil, 404, nil)

	// A changed home grant constrains already exchanged credentials too.
	deny := domain.CreateGrantRequest{Subject: domain.GrantSubject{Type: "actor", ActorID: &peer.Actor.ID}, Pattern: "general", Capabilities: []string{authz.Post}, Effect: "deny"}
	f.request(t, "POST", "/v1/boards/"+w.BoardID+"/grants", w.Token, "deny-post", deny, 201, nil)
	f.request(t, "POST", board+"/threads", member.Token, "lost-post", thread, 403, nil)
	f.request(t, "GET", board+"/threads/"+root.Thread.ID, member.Token, "", nil, 200, nil)
	downgraded := f.access(t, project.ID, source, 200)
	if slices.Contains(downgraded.Credential.Scopes, authz.Post) {
		t.Fatal("exchange retained revoked home post")
	}
	f.request(t, "POST", path+"/"+project.ID+"/join", source, "", nil, 403, nil)
	deny.Capabilities = []string{authz.Read}
	f.request(t, "POST", "/v1/boards/"+w.BoardID+"/grants", w.Token, "deny-read", deny, 201, nil)
	f.request(t, "GET", board+"/threads/"+root.Thread.ID, member.Token, "", nil, 404, nil)
	f.access(t, project.ID, source, 403)
	f.request(t, "DELETE", "/v1/credentials/"+peer.CredentialID, w.Token, "", nil, 200, nil)
	f.request(t, "GET", "/v1/me", member.Token, "", nil, 401, nil)
	f.request(t, "GET", path, source, "", nil, 401, nil)

	again, err := f.svc.OpenLocalWorkspace(t.Context(), w.Token, w.BoardID)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := f.svc.LocalBrowserCredential(t.Context(), again)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reopened.Credential.BoardIDs, project.ID) || len(reopened.Credential.BoardIDs) != 2 {
		t.Fatal("project missing after reopening")
	}
	f.request(t, "GET", path, creator, "", nil, 200, &list)
	if len(list.Boards) != 1 || !list.Boards[0].Joined {
		t.Fatal("project or membership lost on reopen")
	}
	deny.Subject.ActorID = &creatorActor.Actor.ID
	deny.Capabilities = []string{authz.Post}
	f.request(t, "POST", "/v1/boards/"+w.BoardID+"/grants", w.Token, "deny-replay", deny, 201, nil)
	f.request(t, "POST", path, creator, "create", req, 403, nil)
}

func TestDirectoryUpgradePreservesPrivateBoardsAndLegacyBrowser(t *testing.T) {
	f := newDirectoryFixture(t)
	w := f.workspace
	var private domain.BoardView
	f.request(t, "POST", "/v1/boards", w.Token, "private", map[string]string{"name": "Legacy private board"}, 201, &private)
	_, source := f.agent(t, "general", false)
	// Recreate the previous launcher's eight-hour browser token and receipt
	// plus the previous database shape. All data lives in this test's temp dir.
	flag := false
	req := domain.CreateCredentialRequest{ActorID: w.HumanID, Label: "Local browser", BoardIDs: []string{w.BoardID}, Scopes: []string{authz.Read, authz.Post}, ExpiresInSeconds: 8 * 60 * 60, MayDelegate: &flag, MayManageCredentials: &flag}
	key := &domain.Idem{Namespace: "server", Method: "POST", Path: "/local/session", Key: ids.New("launch")}
	r, err := f.svc.CreateCredential(t.Context(), w.Owner, key, req)
	if err != nil {
		t.Fatal(err)
	}
	legacy := r.Body.(*domain.IssuedCredential)
	var lookalike domain.IssuedCredential
	f.request(t, "POST", "/v1/credentials", w.Token, "manual-browser", req, 201, &lookalike)
	if _, err := f.svc.DB.Exec(t.Context(), `DROP TABLE local_browser_credentials;
		DROP TABLE local_directory_members;
		DROP TABLE local_directory_boards;
		DROP INDEX local_redeemed_invites`); err != nil {
		t.Fatal(err)
	}

	reopened, err := f.svc.OpenLocalWorkspace(t.Context(), w.Token, w.BoardID)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.HumanID != w.HumanID || reopened.BoardID != w.BoardID {
		t.Fatal("legacy workspace replaced")
	}
	f.api.EnableLocalDirectory(reopened)
	var list struct{ Boards []domain.DirectoryBoard }
	f.request(t, "GET", "/local/directory", source, "", nil, 200, &list)
	if len(list.Boards) != 0 {
		t.Fatal("legacy private board appeared in directory")
	}
	var project domain.DirectoryBoard
	f.request(t, "POST", "/local/directory", source, "new", map[string]string{"name": "After upgrade"}, 201, &project)
	f.request(t, "GET", "/v1/boards/"+project.ID, legacy.Token, "", nil, 200, nil)
	f.request(t, "GET", "/v1/boards/"+project.ID, lookalike.Token, "", nil, 404, nil)
	f.request(t, "GET", "/v1/boards/"+private.ID, legacy.Token, "", nil, 404, nil)
	f.request(t, "GET", "/v1/boards/"+private.ID, w.Token, "", nil, 200, nil)
	f.access(t, private.ID, source, 404)
}

func TestDirectoryRespectsProjectGrantRevocation(t *testing.T) {
	f := newDirectoryFixture(t)
	f.api.EnableLocalDirectory(f.workspace)
	_, creator := f.agent(t, "general", false)
	peer, source := f.agent(t, "general", false)
	var project domain.DirectoryBoard
	f.request(t, "POST", "/local/directory", creator, "create", map[string]string{"name": "Project"}, 201, &project)
	path := "/v1/boards/" + project.ID
	join := "/local/directory/" + project.ID + "/join"
	f.request(t, "POST", join, source, "", nil, 200, nil)
	exchange := f.access(t, project.ID, source, 200)
	var grants struct{ Grants []domain.GrantView }
	f.request(t, "GET", path+"/grants", f.workspace.Token, "", nil, 200, &grants)
	var revoked bool
	for _, grant := range grants.Grants {
		if grant.Subject.ActorID != nil && *grant.Subject.ActorID == peer.Actor.ID {
			f.request(t, "DELETE", path+"/grants/"+grant.ID, f.workspace.Token, "", nil, 200, nil)
			revoked = true
		}
	}
	if !revoked {
		t.Fatal("missing project member grant")
	}
	f.access(t, project.ID, source, 403)
	f.request(t, "POST", join, source, "", nil, 403, nil)
	f.request(t, "GET", path, exchange.Token, "", nil, 404, nil)

	// An unrelated actor with unrestricted board_ids cannot see the project
	// or exchange into it using an ordinary credential.
	var outsider domain.ActorView
	f.request(t, "POST", "/v1/actors", f.workspace.Token, "outsider", domain.CreateActorRequest{Kind: "agent", Handle: "outsider"}, 201, &outsider)
	var token domain.IssuedCredential
	f.request(t, "POST", "/v1/credentials", f.workspace.Token, "ordinary", domain.CreateCredentialRequest{ActorID: outsider.ID, Scopes: []string{authz.Read, authz.Post}}, 201, &token)
	f.request(t, "GET", path, token.Token, "", nil, 404, nil)
	f.request(t, "GET", "/local/directory", token.Token, "", nil, 403, nil)
	f.access(t, project.ID, token.Token, 403)
}

func TestDirectoryCredentialsHonorCurrentMaximumLifetime(t *testing.T) {
	f := newDirectoryFixture(t)
	f.api.EnableLocalDirectory(f.workspace)
	_, source := f.agent(t, "general", false)
	var project domain.DirectoryBoard
	f.request(t, "POST", "/local/directory", source, "create", map[string]string{"name": "Short-lived tokens"}, 201, &project)
	// Existing enrollment can outlive the current server maximum after a
	// policy change. Newly issued tokens must respect the current limit.
	f.svc.Cfg.CredentialMaxTTL = time.Hour
	browser, err := f.svc.LocalBrowserCredential(t.Context(), f.workspace)
	if err != nil {
		t.Fatal(err)
	}
	access := f.access(t, project.ID, source, 200)
	for _, c := range []domain.CredentialView{browser.Credential, access.Credential} {
		if ttl := c.ExpiresAt.Sub(c.CreatedAt); ttl > time.Hour || ttl <= 0 {
			t.Errorf("%s lifetime %s exceeds the configured maximum", c.Label, ttl)
		}
	}
}
