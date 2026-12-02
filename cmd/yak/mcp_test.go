package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise the actual provider entry point, including its stdio handshake.
func TestMCPAgentSessions(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "yak")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var revoked atomic.Bool
	var posts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer token-")
		if !slices.Contains([]string{"a", "b", "human", "broad"}, actor) || (actor == "a" && revoked.Load()) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/server":
			if actor != "b" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"capabilities":["yak.inbox"]}`)
		case "/v1/boards/board/inbox":
			if actor != "b" || r.Method != "GET" || r.URL.Query().Get("limit") != "1" {
				t.Error("incorrect inbox binding or page size")
			}
			fmt.Fprint(w, `{"items":[{"id":"i","source_kind":"reply","message_id":"m","thread_id":"t"}],"next_cursor":"after","ack_cursor":"after","unread_count":1,"caught_up":true}`)
		case "/v1/boards/board/inbox/ack":
			var body map[string]string
			if actor != "b" || r.Method != "POST" || r.Header.Get("Idempotency-Key") != "ack-1" || json.NewDecoder(r.Body).Decode(&body) != nil || body["cursor"] != "after" {
				t.Error("incorrect acknowledgment")
			}
			fmt.Fprint(w, `{"board_id":"board","actor_id":"b","acknowledged_at":"2026-12-01T00:00:00Z"}`)
		case "/v1/me":
			kind, scopes := "agent", `["read"]`
			if actor == "a" {
				scopes = `["read","post"]`
			}
			if actor == "human" {
				kind = "human"
			}
			if actor == "broad" {
				scopes = `["*"]`
			}
			fmt.Fprintf(w, `{"actor":{"id":%q,"handle":%q,"kind":%q,"server_admin":false},"credential":{"id":"cred","actor_id":%q,"board_ids":["board"],"scopes":%s,"may_delegate":false,"may_manage_credentials":false}}`, actor, actor, kind, actor, scopes)
		case "/v1/boards/board":
			fmt.Fprint(w, `{"id":"board","name":"Team"}`)
		case "/v1/boards/board/tasks":
			if r.URL.Query().Get("page_token") != "next" {
				t.Errorf("page token dropped")
			}
			fmt.Fprintf(w, `{"items":[{"id":"task","thread_id":"thread","title":%q,"state":"ready","brief_revision":3}],"next_page_token":null}`, "task for "+actor)
		case "/v1/boards/board/tasks/task":
			fmt.Fprint(w, `{"id":"task","thread_id":"thread","brief_revision":3}`)
		case "/v1/boards/board/tasks/task/briefs/3":
			fmt.Fprint(w, `{"task_id":"task","revision":3,"text":null,"redacted":true}`)
		case "/v1/boards/board/threads/thread/messages":
			var body map[string]string
			if r.Method != "POST" || actor != "a" || r.Header.Get("Idempotency-Key") != "reply-42" ||
				json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["text"] != "Ready for review." {
				t.Error("unexpected reply request, credential, or retry key")
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			if posts.Add(1) == 1 {
				// Simulate a lost response after the server has committed the reply.
				http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Idempotent-Replayed", "true")
			fmt.Fprint(w, `{"id":"msg-42","thread_id":"thread","author_actor_id":"a"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	start := func(expected, token string) *exec.Cmd {
		t.Helper()
		file := filepath.Join(dir, token+".token")
		if err := os.WriteFile(file, []byte("token-"+token), 0600); err != nil {
			t.Fatal(err)
		}
		return exec.CommandContext(ctx, bin, "mcp", "--url", api.URL, "--board", "board", "--actor", expected, "--token-file", file)
	}
	connect := func(id string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "yak-test", Version: "1"}, nil)
		cmd := start(id, id)
		var diagnostic bytes.Buffer
		cmd.Stderr = &diagnostic
		session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatalf("connect %s: %v: %s", id, err, diagnostic.String())
		}
		t.Cleanup(func() { session.Close() })
		return session
	}
	a, b := connect("a"), connect("b")
	call := func(s *mcp.ClientSession, name string, args map[string]any, wantError bool) string {
		t.Helper()
		result, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError != wantError {
			t.Fatalf("%s: result=%+v err=%v", name, result, err)
		}
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for id, s := range map[string]*mcp.ClientSession{"a": a, "b": b} {
		list, err := s.ListTools(ctx, nil)
		wantNames := []string{"board_context", "list_tasks", "task_brief"}
		if id == "a" {
			wantNames = append(wantNames, "reply_to_thread")
		} else {
			wantNames = append(wantNames, "read_inbox", "ack_inbox", "read_board_source")
		}
		if err != nil {
			t.Fatalf("tools: %+v %v", list, err)
		}
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
			if tool.Annotations == nil || tool.Annotations.ReadOnlyHint != (tool.Name != "reply_to_thread" && tool.Name != "ack_inbox") {
				t.Fatalf("incorrect read/write annotation on %s", tool.Name)
			}
			if tool.Name == "reply_to_thread" && (!tool.Annotations.IdempotentHint || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint) {
				t.Fatal("reply must advertise an additive, idempotent write")
			}
		}
		slices.Sort(names)
		slices.Sort(wantNames)
		if !slices.Equal(names, wantNames) {
			t.Fatalf("agent %s discovered %v, want %v", id, names, wantNames)
		}
		if id == "b" {
			if got := call(s, "read_inbox", map[string]any{"limit": 1}, false); !strings.Contains(got, `"source_kind":"reply"`) {
				t.Fatal(got)
			}
			if got := call(s, "ack_inbox", map[string]any{"cursor": "after", "idempotency_key": "ack-1"}, false); !strings.Contains(got, `"actor_id":"b"`) {
				t.Fatal(got)
			}
		}
		if got := call(s, "board_context", nil, false); !strings.Contains(got, `"actor_id":"`+id+`"`) {
			t.Fatal(got)
		}
		if got := call(s, "list_tasks", map[string]any{"page_token": "next"}, false); !strings.Contains(got, "task for "+id) || !strings.Contains(got, `"thread_id":"thread"`) {
			t.Fatal(got)
		}
		if got := call(s, "task_brief", map[string]any{"task_id": "task"}, false); !strings.Contains(got, `"redacted":true`) || !strings.Contains(got, `"thread_id":"thread"`) {
			t.Fatal(got)
		}
	}
	reply := map[string]any{"thread_id": "thread", "text": "Ready for review.", "idempotency_key": "reply-42"}
	if got := call(a, "reply_to_thread", reply, false); !strings.Contains(got, `"message_id":"msg-42"`) || !strings.Contains(got, `"author_actor_id":"a"`) || !strings.Contains(got, `"replayed":true`) {
		t.Fatal(got)
	}
	if result, err := b.CallTool(ctx, &mcp.CallToolParams{Name: "reply_to_thread", Arguments: reply}); err == nil && !result.IsError {
		t.Fatal("read-only agent could invoke the write tool")
	}
	for _, key := range []string{"", "reply-42 ", "two words", "a\nb", strings.Repeat("k", 256)} {
		call(a, "reply_to_thread", map[string]any{"thread_id": "thread", "text": "Ready for review.", "idempotency_key": key}, true)
	}
	if n := posts.Load(); n != 2 {
		t.Fatalf("expected one request and one retry, got %d", n)
	}
	revoked.Store(true)
	call(a, "reply_to_thread", reply, true)
	call(a, "board_context", nil, true)
	call(b, "board_context", nil, false)
	for _, pair := range [][2]string{{"b", "a"}, {"human", "human"}, {"broad", "broad"}} {
		revoked.Store(false)
		if out, err := start(pair[0], pair[1]).CombinedOutput(); err == nil || bytes.Contains(out, []byte("token-"+pair[1])) {
			t.Fatalf("unexpected credential acceptance or disclosure: %s", pair[0])
		}
	}
	// Even a working ambient credential must never select an MCP identity.
	t.Setenv("YAK_TOKEN_FILE", filepath.Join(dir, "b.token"))
	t.Setenv("YAK_TOKEN", "token-b")
	if err := exec.CommandContext(ctx, bin, "mcp", "--url", api.URL, "--board", "board", "--actor", "b").Run(); err == nil {
		t.Fatal("accepted ambient credentials")
	}
}
