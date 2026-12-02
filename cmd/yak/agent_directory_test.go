package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/ids"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNamedAgentDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("YAK_AGENT", "scout")
	t.Setenv("YAK_BOARD", "ambient")
	t.Setenv("YAK_TOKEN", "unused-owner")
	var homeToken, projectToken string
	var exchanges, reads, fallbackLists int
	var joined, denyDirectory, denyLegacy, wrongIdentity, expired bool
	actor := map[string]any{"id": "actor", "handle": "scout", "display_name": "Scout", "kind": "agent", "server_admin": false}
	credential := func(token, board string, canPost bool) map[string]any {
		scopes := []string{"read"}
		if canPost {
			scopes = append(scopes, "post")
		}
		return map[string]any{"id": strings.Split(token, ".")[1], "board_ids": []string{board}, "actor_id": "actor", "channel_path": "general", "scopes": scopes, "may_manage_credentials": false, "may_delegate": false}
	}
	var issuedCanPost bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.HasPrefix(r.URL.Path, "/local/") && token != homeToken {
			t.Error("directory requests must use the original credential")
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/v1/me":
			var cred map[string]any
			switch token {
			case homeToken:
				cred = credential(token, "home", true)
			case projectToken:
				if expired {
					w.WriteHeader(401)
					return
				}
				cred = credential(token, "project", issuedCanPost)
				if wrongIdentity {
					cred["board_ids"] = []string{"project", "other"}
				}
			default:
				t.Error("unexpected credential")
				w.WriteHeader(401)
				return
			}
			writeJSON(w, 200, map[string]any{"actor": actor, "credential": cred})
		case "/local/directory":
			if denyDirectory {
				w.WriteHeader(404)
				return
			}
			switch r.Method {
			case "GET":
				writeJSON(w, 200, map[string]any{"boards": []any{map[string]any{"id": "project", "name": "Demo", "joined": joined}}})
			case "POST":
				var req map[string]string
				if json.NewDecoder(r.Body).Decode(&req) != nil || req["name"] != "Demo" || r.Header.Get("Idempotency-Key") != "retry" {
					t.Error("create must send chosen name and idempotency key")
				}
				writeJSON(w, 201, map[string]any{"id": "created", "name": "Demo", "joined": true})
			default:
				w.WriteHeader(405)
			}
		case "/local/directory/project/access":
			if r.Method != "POST" {
				t.Error("invalid exchange method")
			}
			exchanges++
			expired = false
			projectToken = "yak." + ids.New("cred") + "." + ids.Secret()
			issuedCanPost = joined
			writeJSON(w, 201, map[string]any{"credential": credential(projectToken, "project", joined), "token": projectToken})
		case "/local/directory/project/join":
			if r.Method != "POST" {
				t.Error("invalid join method")
			}
			joined = true
			writeJSON(w, 200, map[string]any{"id": "project", "name": "Demo", "joined": true})
		case "/v1/boards/home":
			writeJSON(w, 200, map[string]any{"id": "home", "name": "Invited board"})
		case "/v1/boards/project":
			if token != projectToken || token == "" {
				t.Error("read must use scoped credential")
			}
			reads++
			writeJSON(w, 200, map[string]string{"id": "project"})
		case "/v1/boards":
			fallbackLists++
			if denyLegacy {
				http.Error(w, homeToken, http.StatusUnauthorized)
				return
			}
			if token != homeToken {
				t.Error("legacy listing must keep original credential")
			}
			writeJSON(w, 200, map[string]any{"boards": []any{map[string]string{"id": "home"}}})
		case "/v1/server":
			writeJSON(w, 200, map[string]any{})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	p := agentProfile{URL: api.URL, Board: "home", Channel: "general", Handle: "scout", Name: "Scout", Credential: ids.New("cred"), InviteDigest: "digest", Actor: "actor"}
	agents, err := agentsDir(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareAgent(agents, p); err != nil {
		t.Fatal(err)
	}
	raw, err := privateRead(filepath.Join(agents, p.Handle, "token"))
	if err != nil {
		t.Fatal(err)
	}
	homeToken = strings.TrimSpace(string(raw))
	run := func(args ...string) string {
		t.Helper()
		out, err := inviteCLI(args...)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, homeToken) || (projectToken != "" && strings.Contains(out, projectToken)) {
			t.Fatal("credential printed")
		}
		return out
	}
	out := run("board", "list")
	if !strings.Contains(out, "Invited board") || !strings.Contains(out, "Demo") {
		t.Fatal("directory must include discoverable projects and invited board")
	}
	run("board", "create", "--name", "Demo", "--idempotency-key", "retry")
	run("board", "create", "Demo", "--idempotency-key", "retry")
	read := []string{"--agent", "scout", "--board", "project", "board", "show"}
	run(read...)
	run(read...)
	if exchanges != 1 || reads != 2 || issuedCanPost {
		t.Fatalf("expected two reads using one read-only exchange, got %d reads and %d exchanges", reads, exchanges)
	}
	run("board", "join", "project")
	run(read...)
	if exchanges != 2 || !issuedCanPost {
		t.Fatal("join must upgrade cached read-only access")
	}
	expired = true
	run(read...)
	if exchanges != 3 {
		t.Fatal("expired scoped credential must refresh")
	}
	wrongIdentity = true
	if _, err := inviteCLI(read...); err == nil {
		t.Fatal("accepted multi-board credential for a saved agent")
	}
	if _, err := inviteCLI("--agent", "scout", "--board", "project", "mcp"); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("MCP must reject invalid credential binding: %v", err)
	}
	run("--board", "home", "board", "show")
	denyDirectory = true
	run("board", "list")
	if fallbackLists != 1 {
		t.Fatal("legacy agent must still list its invited board")
	}
	denyLegacy = true
	if _, err := inviteCLI("board", "list"); err == nil || strings.Contains(err.Error(), homeToken) || exitCode(err) != exitAuth {
		t.Fatal("legacy directory error must retain status and redact the credential")
	}
	files, err := os.ReadDir(filepath.Join(agents, p.Handle))
	if err != nil {
		t.Fatal(err)
	}
	var cached []string
	for _, file := range files {
		if slices.Contains([]string{"identity.json", "token"}, file.Name()) {
			continue
		}
		data, err := privateRead(filepath.Join(agents, p.Handle, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), projectToken) {
			cached = append(cached, file.Name())
		}
	}
	if len(cached) != 1 {
		t.Error("expected one private per-board credential file")
	}
}

func TestLocalProjectCLIAndMCP(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "db")
	t.Setenv("YAK_DATA_DIR", data)
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "owner.json"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("YAK_AGENT", "")
	for _, key := range []string{"URL", "TOKEN", "TOKEN_FILE", "BOARD", "PROFILE"} {
		t.Setenv("YAK_"+key, "")
		t.Setenv("ABBY_"+key, "")
	}
	home, _ := startLocalCommand(t, data)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "yak")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", args, err, out)
		}
		return out
	}
	for _, handle := range []string{"creator", "guest"} {
		invite := filepath.Join(dir, handle+".json")
		run("--profile", "local", "invite", "create", "--out", invite)
		run("join", "--name", handle, "--invite", invite)
	}
	var created directoryBoard
	if err := json.Unmarshal(run("--agent", "creator", "board", "create", "Demo"), &created); err != nil || created.ID == "" || !created.Joined {
		t.Fatalf("unexpected create response: %v %+v", err, created)
	}
	var boardList struct{ Boards []directoryBoard }
	if err := json.Unmarshal(run("--agent", "guest", "board", "list"), &boardList); err != nil ||
		!slices.Contains(boardList.Boards, directoryBoard{ID: created.ID, Name: "Demo"}) ||
		!slices.ContainsFunc(boardList.Boards, func(b directoryBoard) bool { return b.ID == home.Board && b.Joined }) {
		t.Fatalf("unexpected guest directory: %v %+v", err, boardList)
	}
	getIdentity := func(args ...string) (actor string, scopes []string) {
		t.Helper()
		var me struct {
			Actor      struct{ ID string }
			Credential mcpCredential
		}
		if err := json.Unmarshal(run(append(args, "me")...), &me); err != nil || me.Actor.ID == "" {
			t.Fatalf("could not read actor: %v", err)
		}
		return me.Actor.ID, me.Credential.Scopes
	}
	guest := []string{"--agent", "guest", "--board", created.ID}
	original, _ := getIdentity("--agent", "guest")
	id, scopes := getIdentity(guest...)
	if id != original || !slices.Equal(scopes, []string{"read"}) {
		t.Fatal("expected read-only project credential for the original guest")
	}
	matchMCP := func(canPost bool) {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "project-test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.CommandContext(ctx, bin, append(guest, "mcp")...)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		tools, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "reply_to_thread" }) != canPost {
			t.Fatal("MCP tools do not match project membership")
		}
		got, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "board_context"})
		if err != nil || got.IsError {
			t.Fatalf("MCP board context: %v %v", got, err)
		}
		raw, _ := json.Marshal(got.StructuredContent)
		var b mcpBoardContext
		if json.Unmarshal(raw, &b) != nil || b.ActorID != original || b.BoardID != created.ID {
			t.Fatalf("wrong MCP identity: %s", raw)
		}
	}
	matchMCP(false)
	run("--agent", "guest", "board", "join", created.ID)
	run(append(guest, "post", "general", "--title", "Guest update", "--text", "Joined the demo project.")...)
	matchMCP(true)
}
