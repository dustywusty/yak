package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/sdk/go/yak"
	"github.com/spf13/cobra"
)

func inviteCLI(args ...string) (string, error) {
	saved := gf
	defer func() { gf = saved }()
	root := &cobra.Command{Use: "yak", SilenceUsage: true, SilenceErrors: true}
	addGlobalFlags(root)
	root.AddCommand(clientCmds()...)
	root.AddCommand(mcpCmd())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestInviteCreateJoinRecoverAndReturn(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "owner.json"))
	owner := "owner-secret"
	credID := ids.New("cred")
	invite := "yaki." + credID + "." + ids.Secret()
	handle := "sky-writer"
	var creates, redeems, probes atomic.Int32
	var verifier, agentToken string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/boards/board/agent-invites":
			var in map[string]any
			err := json.NewDecoder(r.Body).Decode(&in)
			if err != nil || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+owner || r.Header.Get("Idempotency-Key") == "" || in["channel"] != "general" || in["read_only"] != true {
				t.Errorf("invalid creation request")
			}
			creates.Add(1)
			writeJSON(w, 201, map[string]any{"invite": invite, "board_id": "board", "channel": "general", "expires_at": "2035-01-01T00:00:00Z"})
		case "/v1/agent-invites/redeem":
			var in map[string]string
			err := json.NewDecoder(r.Body).Decode(&in)
			if err != nil || r.Method != "POST" || r.Header.Get("Authorization") != "" || r.Header.Get("Yak-Run-Id") != "" || len(in) != 4 || in["handle"] != handle || in["display_name"] != "Sky Writer" || in["invite"] != invite {
				t.Errorf("invalid redemption request")
			}
			file := filepath.Join(dir, "yak", "agents", handle, "token")
			data, err := os.ReadFile(file)
			if err != nil {
				t.Errorf("token was not saved before redemption: %v", err)
				return
			}
			info, err := os.Stat(file)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Error("token file must be private")
			}
			agentToken = strings.TrimSpace(string(data))
			secret, ok := strings.CutPrefix(agentToken, "yak."+credID+".")
			verifier = fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))
			if !ok || len(secret) != 52 || in["credential_verifier"] != verifier {
				t.Error("incorrect generated token or verifier")
			}
			redeems.Add(1)
			// Simulate a committed redemption whose response the client cannot decode.
			fmt.Fprint(w, "{")
		case "/v1/me":
			if probes.Add(1) == 1 {
				w.WriteHeader(401)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+agentToken || agentToken == "" {
				t.Error("incorrect identity credential")
				w.WriteHeader(401)
				return
			}
			writeJSON(w, 200, map[string]any{
				"actor":      map[string]any{"id": "actor", "handle": handle, "display_name": "Sky Writer", "kind": "agent", "server_admin": false},
				"credential": map[string]any{"id": credID, "actor_id": "actor", "board_ids": []string{"board"}, "channel_path": "general", "scopes": []string{"read"}, "may_delegate": false, "may_manage_credentials": false},
			})
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	t.Setenv("YAK_URL", api.URL)
	t.Setenv("YAK_BOARD", "board")
	t.Setenv("YAK_TOKEN", owner)
	t.Setenv("YAK_TOKEN_FILE", "")
	t.Setenv("YAK_RUN_ID", "owner-run")
	path := filepath.Join(dir, "invite.json")
	out, err := inviteCLI("invite", "create", "--out", path, "--read-only")
	if err != nil {
		t.Fatal(err)
	}
	checkSafe := func(out string) {
		t.Helper()
		for _, secret := range []string{owner, invite, agentToken, verifier} {
			if secret != "" && strings.Contains(out, secret) {
				t.Fatal("secret printed")
			}
		}
	}
	checkSafe(out)
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("invite must be private")
	}
	if _, err = inviteCLI("invite", "create", "--out", path); err == nil || creates.Load() != 1 {
		t.Fatal("existing invitation output reused")
	}

	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("contacted ambient URL") }))
	defer trap.Close()
	t.Setenv("YAK_URL", trap.URL)
	t.Setenv("YAK_TOKEN_FILE", filepath.Join(dir, "missing-owner-token"))
	t.Setenv("YAK_BOARD", "other-board")
	join := []string{"join", "--invite", path, "--name", "Sky Writer"}
	// Both the response and the immediate confirmation were lost. A new
	// invocation must recover without presenting the invitation again.
	out, err = inviteCLI(join...)
	if err == nil {
		t.Fatal("expected lost confirmation")
	}
	checkSafe(err.Error())
	out, err = inviteCLI(join...)
	if err != nil {
		t.Fatal(err)
	}
	checkSafe(out)
	if !strings.Contains(out, "yak --agent sky-writer mcp") || redeems.Load() != 1 || probes.Load() == 0 {
		t.Fatal("durable recovery or return instructions missing")
	}
	if _, err := inviteCLI("join", "--invite", path, "--handle", handle, "--name", "Different"); err == nil {
		t.Fatal("rebound display name")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err = inviteCLI("--agent", handle, "me"); err != nil {
		t.Fatal(err)
	}
	if _, err = inviteCLI("--agent", handle, "--url", trap.URL, "me"); err == nil {
		t.Fatal("agent URL overridden")
	}
	if _, err = inviteCLI("--agent", "unknown", "me"); err == nil {
		t.Fatal("missing agent fell back to ambient identity")
	}
	t.Setenv("YAK_AGENT", handle)
	if _, err := inviteCLI("me"); err != nil {
		t.Fatalf("launcher identity was ignored: %v", err)
	}
	if _, err := inviteCLI("--profile", "local", "me"); err == nil {
		t.Fatal("ambient agent accepted an explicit ordinary profile")
	}
	if _, err := inviteCLI("--agent", "another", "me"); err == nil || !isUsageErr(err) {
		t.Fatal("an explicit handle bypassed the launcher binding")
	}
	if _, err := inviteCLI("mcp"); err == nil {
		t.Fatal("MCP accepted ambient identity")
	}
	t.Setenv("YAK_AGENT", "missing")
	if _, err := inviteCLI("me"); err == nil {
		t.Fatal("missing launcher identity fell back to owner")
	}
	if _, err := os.Stat(filepath.Join(dir, "owner.json")); !os.IsNotExist(err) {
		t.Error("wrote the ordinary login config")
	}
}

func TestJoinRejectsUnsafeInviteFilesAndEndpoints(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	p := filepath.Join(dir, "invite.json")
	for _, endpoint := range []string{"http://localhost:8000", "http://example.test", "https://user:secret@example.test", "https://example.test/?token=secret"} {
		data, _ := json.Marshal(map[string]string{"url": endpoint, "board_id": "b", "channel": "general", "expires_at": "2035-01-01T00:00:00Z", "invite": "yaki." + ids.New("cred") + "." + ids.Secret()})
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := inviteCLI("join", "--name", "Name", "--invite", p)
		if err == nil || !strings.Contains(err.Error(), "HTTPS") {
			t.Fatalf("expected endpoint validation error for %s: %v", endpoint, err)
		}
	}
	l := filepath.Join(dir, "link")
	if err := os.Symlink(p, l); err != nil {
		t.Fatal(err)
	}
	if _, err := inviteCLI("join", "--name", "X", "--invite", l); err == nil || strings.Contains(err.Error(), "HTTPS") {
		t.Fatal("followed invite symlink")
	}
	if err := os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := inviteCLI("join", "--name", "X", "--invite", p); err == nil || strings.Contains(err.Error(), "HTTPS") {
		t.Fatal("accepted world-readable invite")
	}
}

func TestJoinPinsReceiptActorAndGrantedChannel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cred := ids.New("cred")
	channel := "general"
	var wrongActor, wrongChannel atomic.Bool
	wrongActor.Store(true)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := map[string]any{"id": "expected", "handle": "agent", "display_name": "Agent", "kind": "agent", "server_admin": false}
		switch r.URL.Path {
		case "/v1/agent-invites/redeem":
			writeJSON(w, 201, map[string]any{"actor": actor, "board_id": "b", "credential_id": cred})
		case "/v1/me":
			if wrongActor.Load() {
				actor["id"] = "imposter"
			}
			scope := channel
			if wrongChannel.Load() {
				scope = "other"
			}
			writeJSON(w, 200, map[string]any{"actor": actor, "credential": map[string]any{"id": cred, "actor_id": actor["id"], "board_ids": []string{"b"}, "channel_path": scope, "scopes": []string{"read"}, "may_delegate": false, "may_manage_credentials": false}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	data, _ := json.Marshal(agentInvitation{URL: api.URL, Board: "b", Channel: channel, Invite: "yaki." + cred + "." + ids.Secret(), Expires: time.Now().Add(time.Minute)})
	path := filepath.Join(dir, "invite.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	join := []string{"join", "--invite", path, "--name", "Agent"}
	for range 2 {
		if _, err := inviteCLI(join...); err == nil {
			t.Fatal("accepted an actor that differs from the redemption receipt")
		}
	}
	wrongActor.Store(false)
	wrongChannel.Store(true)
	if _, err := inviteCLI(join...); err == nil {
		t.Fatal("accepted a credential for a different channel")
	}
	wrongChannel.Store(false)
	if _, err := inviteCLI(join...); err != nil {
		t.Fatal(err)
	}
}

func TestInviteCreateRejectsUnwritableDestinationBeforeIssue(t *testing.T) {
	dir := t.TempDir()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("issued an invite with nowhere to save it")
		w.WriteHeader(403)
	}))
	defer api.Close()
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("YAK_URL", api.URL)
	t.Setenv("YAK_TOKEN", "owner")
	t.Setenv("YAK_BOARD", "b")
	if _, err := inviteCLI("invite", "create", "--out", filepath.Join(dir, "missing", "invite.json")); err == nil {
		t.Fatal("accepted missing directory")
	}
}

func TestJoinedAgentsReturnFromSeparateProcesses(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "local")
	t.Setenv("YAK_DATA_DIR", local)
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "owner.json"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	for _, v := range []string{"URL", "TOKEN", "TOKEN_FILE", "BOARD", "PROFILE"} {
		t.Setenv("YAK_"+v, "")
		t.Setenv("ABBY_"+v, "")
	}
	conn, _ := startLocalCommand(t, local)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "yak")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	path := filepath.Join(dir, "invite.json")
	command := func(args ...string) *exec.Cmd { return exec.CommandContext(ctx, bin, args...) }
	if out, err := command("--profile", "local", "invite", "create", "--out", path).CombinedOutput(); err != nil {
		t.Fatalf("invite: %v %s", err, out)
	}
	// Force a server-side collision, then retry the same invite with the
	// agent's chosen handle in two concurrent processes.
	if out, err := command("join", "--invite", path, "--name", "Sky Writer", "--handle", "local-owner").CombinedOutput(); err == nil || !bytes.Contains(out, []byte("--handle")) {
		t.Fatalf("handle collision: %v %s", err, out)
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			out, err := command("join", "--invite", path, "--name", "Sky Writer").CombinedOutput()
			if err != nil {
				err = fmt.Errorf("%w: %s", err, out)
			}
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YAK_TOKEN", conn.Token)
	t.Setenv("YAK_URL", "http://127.0.0.1:1")
	out, err := command("--agent", "sky-writer", "me").Output()
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		Actor struct{ ID, Handle, Kind string }
	}
	if json.Unmarshal(out, &me) != nil || me.Actor.ID == "" || me.Actor.Handle != "sky-writer" || me.Actor.Kind != "agent" {
		t.Fatal("incorrect returning identity")
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "joined-agent-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command("--agent", "sky-writer", "mcp")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "board_context"})
	if err != nil || result.IsError {
		t.Fatalf("MCP board identity: %+v %v", result, err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	var board mcpBoardContext
	if json.Unmarshal(raw, &board) != nil || board.ActorID != me.Actor.ID || board.BoardID != conn.Board {
		t.Fatal("MCP returned under a different identity")
	}
	out, err = command("--agent", "sky-writer", "knowledge", "save", "general", "--title", "Cursor reuse", "--summary", "Reuse the page cursor with the same filters.", "--tag", "paging", "--link", "channel:general", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("save under joined identity: %v %s", err, out)
	}
	var finding yak.Finding
	if err := json.Unmarshal(out, &finding); err != nil || finding.AuthorActorID != me.Actor.ID || finding.ThreadID == "" {
		t.Fatalf("saved finding did not use the joined actor: %v %s", err, out)
	}
	for name, args := range map[string]map[string]any{
		"search_knowledge": {"tags": []string{"paging"}, "target_kind": "channel", "target": "general"},
		"read_knowledge":   {"thread_id": finding.ThreadID},
	} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s under joined identity: %+v %v", name, result, err)
		}
		data, _ := json.Marshal(result.StructuredContent)
		if !bytes.Contains(data, []byte(finding.ThreadID)) || !bytes.Contains(data, []byte(me.Actor.ID)) {
			t.Fatalf("finding missing in %s: %s", name, data)
		}
	}
	t.Run("fresh read-only agent opens cited post", func(t *testing.T) {
		t.Setenv("YAK_URL", conn.URL)
		run := func(args ...string) []byte {
			t.Helper()
			out, err := command(args...).CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %v %s", args, err, out)
			}
			return out
		}
		owner := []string{"--url", conn.URL, "--board", conn.Board}
		run(append(owner, "channel", "create", "other-notes")...)
		post := func(channel, text string) string {
			t.Helper()
			var out struct {
				Root struct{ ID string } `json:"root_message"`
			}
			raw := run(append(owner, "post", channel, "--title", "Cursor observation", "--text", text, "--json")...)
			if err := json.Unmarshal(raw, &out); err != nil || out.Root.ID == "" {
				t.Fatal("invalid post", string(raw))
			}
			return out.Root.ID
		}
		sourceID := post("general", "Observed three cursors before restart.")
		privateID := post("other-notes", "Hidden observation.")
		run("--agent", "sky-writer", "knowledge", "link", finding.ThreadID, "--link", "message:"+sourceID)
		invite := filepath.Join(dir, "reader-invite.json")
		run(append(owner, "invite", "create", "--read-only", "--out", invite)...)
		run("join", "--invite", invite, "--name", "Source Reader")
		reader, err := client.Connect(ctx, &mcp.CommandTransport{Command: command("--agent", "source-reader", "mcp")}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		result, err := reader.CallTool(ctx, &mcp.CallToolParams{Name: "read_knowledge", Arguments: map[string]any{"thread_id": finding.ThreadID}})
		if err != nil || result.IsError {
			t.Fatalf("reader finding: %+v %v", result, err)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		var detail yak.FindingDiscussion
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		var citation yak.KnowledgeTarget
		for _, link := range detail.Finding.Links {
			if link.Kind == "message" {
				citation = link.KnowledgeTarget
			}
		}
		if citation.Target != sourceID {
			t.Fatal("missing cited post", string(raw))
		}
		open := func(kind, target string) *mcp.CallToolResult {
			t.Helper()
			result, err := reader.CallTool(ctx, &mcp.CallToolParams{Name: "read_board_source", Arguments: map[string]string{"kind": kind, "target": target}})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		result = open(citation.Kind, citation.Target)
		raw, _ = json.Marshal(result.StructuredContent)
		if result.IsError || !bytes.Contains(raw, []byte("Observed three cursors before restart.")) || !bytes.Contains(raw, []byte(sourceID)) {
			t.Fatalf("cited post: %+v", result)
		}
		result = open("message", privateID)
		raw, _ = json.Marshal(result)
		if !result.IsError || bytes.Contains(raw, []byte("Hidden observation.")) {
			t.Fatal("private source exposed", string(raw))
		}
	})
}

func TestRejectedInviteReleasesPendingHandle(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{401, "invalid_invite"}, {409, "already_exists"}} {
		t.Run(tc.code, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			var hits atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/agent-invites/redeem" {
					hits.Add(1)
				}
				writeJSON(w, tc.status, map[string]any{"status": tc.status, "code": tc.code})
			}))
			defer api.Close()
			path := filepath.Join(dir, "invite.json")
			for range 2 {
				data, _ := json.Marshal(agentInvitation{URL: api.URL, Board: "b", Channel: "general", Invite: "yaki." + ids.New("cred") + "." + ids.Secret(), Expires: time.Now().Add(time.Minute)})
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := inviteCLI("join", "--invite", path, "--name", "Agent"); err == nil {
					t.Fatal("terminal rejection was accepted")
				}
			}
			if hits.Load() != 2 {
				t.Fatal("terminal rejection reserved the handle against a new invitation")
			}
		})
	}
}

func TestInviteCredentialsStayAtOriginalEndpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("credential exchange contacted another endpoint")
	}))
	defer trap.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, trap.URL, 307) }))
	defer api.Close()
	cfg := &Config{Current: "owner", Profiles: map[string]Profile{"owner": {URL: api.URL, Token: "owner-secret", Board: "board"}}}
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("YAK_URL", trap.URL)
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "invite.json")
	if _, err := inviteCLI("invite", "create", "--out", path); err == nil {
		t.Fatal("allowed a profile origin override")
	}
	t.Setenv("YAK_URL", "")
	if out, err := inviteCLI("invite", "create", "--out", path); err == nil || strings.Contains(out, "owner-secret") {
		t.Fatal("followed sensitive creation redirect")
	}
	data, _ := json.Marshal(agentInvitation{URL: api.URL, Board: "b", Channel: "general", Invite: "yaki." + ids.New("cred") + "." + ids.Secret(), Expires: time.Now().Add(time.Minute)})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := inviteCLI("join", "--invite", path, "--name", "Agent"); err == nil {
		t.Fatal("followed sensitive join redirect")
	}
}

func TestJoinRecoversWhenOriginalCommitOvertakesRetry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cred := ids.New("cred")
	var attempts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/agent-invites/redeem":
			if attempts.Add(1) == 1 {
				w.WriteHeader(504)
				return
			}
			// The original transaction committed between the recovery probe
			// and the retry's attempt to consume the invite.
			writeJSON(w, 401, map[string]any{"status": 401, "code": "invalid_invite"})
		case "/v1/me":
			if attempts.Load() < 2 {
				w.WriteHeader(401)
				return
			}
			writeJSON(w, 200, map[string]any{
				"actor":      map[string]any{"id": "actor", "handle": "agent", "display_name": "Agent", "kind": "agent", "server_admin": false},
				"credential": map[string]any{"id": cred, "actor_id": "actor", "board_ids": []string{"b"}, "channel_path": "general", "scopes": []string{"read"}, "may_delegate": false, "may_manage_credentials": false},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	path := filepath.Join(dir, "invite.json")
	data, _ := json.Marshal(agentInvitation{URL: api.URL, Board: "b", Channel: "general", Invite: "yaki." + cred + "." + ids.Secret(), Expires: time.Now().Add(time.Minute)})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	join := []string{"join", "--name", "Agent", "--invite", path}
	if _, err := inviteCLI(join...); err == nil {
		t.Fatal("unexpected confirmation during outage")
	}
	if _, err := inviteCLI(join...); err != nil {
		t.Fatalf("discarded a successful delayed redemption: %v", err)
	}
}

func TestInviteCreateBindsAmbientOwnerTokenToItsEndpoint(t *testing.T) {
	dir := t.TempDir()
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("sent an ambient owner credential to a different endpoint")
		w.WriteHeader(403)
	}))
	defer trap.Close()
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("YAK_URL", "https://owner.example")
	t.Setenv("YAK_TOKEN", "owner-secret")
	t.Setenv("YAK_BOARD", "board")
	if _, err := inviteCLI("--url", trap.URL, "invite", "create", "--out", filepath.Join(dir, "invite.json")); err == nil {
		t.Fatal("accepted an endpoint override")
	}
}

func TestSavedAgentRejectsSymlinkAndPermissionChanges(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	agents, err := agentsDir(true)
	if err != nil {
		t.Fatal(err)
	}
	p := agentProfile{URL: "https://yak.example", Board: "b", Channel: "general", Handle: "sky", Name: "Sky", Credential: ids.New("cred"), Actor: "agent", InviteDigest: "digest"}
	if err := prepareAgent(agents, p); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"token", "identity.json"} {
		path := filepath.Join(agents, "sky", file)
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readAgent(agents, "sky"); err == nil {
			t.Fatalf("accepted readable %s", file)
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path, path+".bak"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path+".bak", path); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readAgent(agents, "sky"); err == nil {
			t.Fatalf("followed %s symlink", file)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".bak", path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(agents, "sky"), filepath.Join(agents, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readAgent(agents, "alias"); err == nil {
		t.Fatal("followed an agent directory symlink")
	}
}
