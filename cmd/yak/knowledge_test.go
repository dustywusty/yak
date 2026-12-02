package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Exercise the actual executable and MCP initialization so capability discovery,
// tool schemas, caller identity and retry keys are checked at the wire boundary.
func TestKnowledgeClients(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "yak")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for _, env := range []string{"AGENT", "TOKEN", "TOKEN_FILE", "BOARD", "PROFILE", "URL"} {
		t.Setenv("YAK_"+env, "")
		t.Setenv("ABBY_"+env, "")
	}
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "config.json"))
	for _, actor := range []string{"writer", "reader", "legacy"} {
		if err := os.WriteFile(filepath.Join(dir, actor), []byte(actor), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const root = "/v1/boards/b/knowledge"
	const sourceURL = "https://example.org/docs?key=a:b"
	finding := map[string]any{"thread_id": "f1", "title": "Paging", "summary": "Use the cursor.", "tags": []string{"storage", "paging"}, "board_id": "b", "channel_path": "research", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z", "author_actor_id": "writer", "links": []any{map[string]string{"kind": "task", "target": "t1", "title": "Check paging"}}}
	newFinding := map[string]any{"channel": "research", "title": "Paging", "summary": "Use the cursor.", "tags": []any{"storage", "paging"}, "links": []any{map[string]any{"kind": "url", "target": sourceURL}}}
	linkBody := map[string]any{"links": []any{map[string]any{"kind": "task", "target": "t1"}}}
	var writes, requests, discoveryFailure atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !slices.Contains([]string{"writer", "reader", "legacy"}, actor) {
			t.Errorf("unexpected binding %q", actor)
			http.Error(w, "unauthorized", 401)
			return
		}
		switch r.URL.Path {
		case "/v1/me":
			scopes := []string{"read"}
			if actor != "reader" {
				scopes = append(scopes, "post")
			}
			writeJSON(w, 200, map[string]any{"actor": map[string]any{"id": actor, "handle": actor, "kind": "agent", "server_admin": false}, "credential": map[string]any{"id": "cred", "actor_id": actor, "board_ids": []string{"b"}, "scopes": scopes, "may_manage_credentials": false, "may_delegate": false}})
			return
		case "/v1/server":
			switch discoveryFailure.Load() {
			case 500:
				http.Error(w, "sensitive proxy diagnostic", 500)
				return
			case 200:
				writeJSON(w, 200, map[string]any{"error": "sensitive proxy diagnostic"})
				return
			}
			caps := []string{"yak.knowledge.future"}
			if actor != "legacy" {
				caps = append(caps, "yak.knowledge")
			}
			writeJSON(w, 200, map[string]any{"capabilities": caps})
			return
		}
		requests.Add(1)
		if actor == "legacy" {
			t.Errorf("used unsupported endpoint %s", r.URL)
			http.NotFound(w, r)
			return
		}
		if r.Method == "POST" {
			writes.Add(1)
			body := map[string]any{}
			want, key := newFinding, "save-key"
			status := http.StatusCreated
			if r.Header.Get("Idempotency-Key") == "quick-key" {
				want, key = map[string]any{"channel": "research", "title": "Check the cursor.", "summary": "Check the cursor.\nIt expires after use."}, "quick-key"
			}
			if r.URL.Path == root+"/f1/links" {
				want, key, status = linkBody, "link-key", http.StatusOK
			} else if r.URL.Path != root {
				t.Errorf("unexpected POST %s", r.URL)
			}
			if actor != "writer" || json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, want) || r.Header.Get("Idempotency-Key") != key {
				t.Errorf("wrong write %s body %+v key %q actor %s", r.URL, body, r.Header.Get("Idempotency-Key"), actor)
			}
			if writes.Load() == 1 {
				http.Error(w, "retry", 503)
				return
			}
			writeJSON(w, status, finding)
			return
		}
		q := r.URL.Query()
		page := q.Get("page_token")
		var next *string
		if page == "" {
			next = new("p2")
		} else if page != "p2" && page != "p3" {
			t.Errorf("bad token %q", page)
		}
		switch r.URL.Path {
		case root:
			if q.Get("q") != "cursor state" || !slices.Equal(q["tag"], []string{"storage", "paging"}) || q.Get("channel") != "research" || q.Get("target_kind") != "url" || q.Get("target") != sourceURL {
				t.Errorf("incorrect filters %v", q)
			}
			writeJSON(w, 200, map[string]any{"findings": []any{finding}, "next_page_token": next})
		case "/v1/boards/b/tasks/t1":
			writeJSON(w, 200, map[string]any{"id": "t1", "thread_id": "source-thread", "channel_path": "research", "state": "ready", "brief_revision": 2, "title": "Check paging"})
		case "/v1/boards/b/tasks/t1/briefs/2":
			writeJSON(w, 200, map[string]any{"task_id": "t1", "revision": 2, "text": "Check page-token continuity."})
		case "/v1/boards/b/threads/source-thread":
			writeJSON(w, 200, map[string]any{"thread": map[string]any{"id": "source-thread", "title": "Observed cursor", "channel_path": "research", "root_message_id": "m0"}})
		case "/v1/boards/b/threads/source-thread/messages":
			if page == "p3" {
				writeJSON(w, 200, map[string]any{"messages": []any{}, "next_page_token": nil})
				return
			}
			if q.Get("limit") != "1" || page != "p2" {
				t.Errorf("invalid source page %v", q)
			}
			writeJSON(w, 200, map[string]any{"messages": []any{map[string]any{"id": "m2", "thread_id": "source-thread", "author_actor_id": "observer", "text": "Reproduced after restart."}}, "next_page_token": "p3"})
		case root + "/f1":
			body := any("Use the cursor.")
			if page == "p2" {
				body = nil
			}
			msg := map[string]any{"id": "m1", "labels": map[string]string{}, "mentions": []string{}, "is_root": page == "", "text": body, "author_actor_id": "writer", "created_at": "2026-01-01T00:00:00Z"}
			writeJSON(w, 200, map[string]any{"finding": finding, "messages": []any{msg}, "next_page_token": next})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
		if limit := q.Get("limit"); limit != "" && limit != "1" {
			t.Errorf("bad limit %s", limit)
		}
	}))
	defer api.Close()
	cli := func(stdin, actor string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, append([]string{"--url", api.URL, "--board", "b", "--token-file", filepath.Join(dir, actor)}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	searchArgs := []string{"knowledge", "search", "cursor", "state", "--channel", "research", "--tag", "storage", "--tag", "paging", "--link", "url:" + sourceURL}
	t.Run("CLI", func(t *testing.T) {
		run := func(stdin string, args ...string) string {
			t.Helper()
			s, err := cli(stdin, "writer", args...)
			if err != nil {
				t.Fatalf("%v: %v %s", args, err, s)
			}
			return s
		}
		out := run("Use the cursor.\n", "knowledge", "save", "research", "--title", "Paging", "--tag", "storage", "--tag", "paging", "--link", "url:"+sourceURL, "--idempotency-key", "save-key", "--json")
		var saved map[string]any
		if err := json.Unmarshal([]byte(out), &saved); err != nil || saved["thread_id"] != "f1" {
			t.Fatal(out)
		}
		run("Use the cursor.\n", "knowledge", "save", "research", "--title", "Paging", "--summary", "-", "--tag", "storage", "--tag", "paging", "--link", "url:"+sourceURL, "--idempotency-key", "save-key")
		run("", "knowledge", "save", "research", "Check the cursor.\nIt expires after use.", "--idempotency-key", "quick-key")
		if _, err := cli("", "writer", "knowledge", "save", "research", "one", "--summary", "two"); err == nil {
			t.Fatal("accepted two finding summaries")
		}
		out = run("", "knowledge", "link", "f1", "--link", "task:t1", "--idempotency-key", "link-key")
		if !strings.Contains(out, "t1") || !strings.Contains(out, "f1") {
			t.Fatal(out)
		}
		out = run("", append(slices.Clone(searchArgs), "--json")...)
		var page struct {
			Findings []any
			Next     *string `json:"next_page_token"`
		}
		if err := json.Unmarshal([]byte(out), &page); err != nil || len(page.Findings) != 2 || page.Next != nil {
			t.Fatal(out)
		}
		out = run("", append(slices.Clone(searchArgs), "--limit", "1")...)
		if !strings.Contains(out, "f1") || !strings.Contains(out, "Paging") || !strings.Contains(out, "p2") {
			t.Fatal(out)
		}
		out = run("", "knowledge", "show", "f1", "--json")
		var detail struct {
			Finding  map[string]any
			Messages []map[string]any
		}
		if err := json.Unmarshal([]byte(out), &detail); err != nil || detail.Finding["title"] != "Paging" || len(detail.Messages) != 2 || detail.Messages[0]["text"] != "Use the cursor." || detail.Messages[1]["text"] != nil {
			t.Fatal(out)
		}
		if out, err := cli("", "legacy", searchArgs...); err == nil || !strings.Contains(out, "yak.knowledge") {
			t.Fatal("missing capability error", out)
		}
	})
	t.Run("MCP discovery failure", func(t *testing.T) {
		defer discoveryFailure.Store(0)
		for _, status := range []int32{500, 200} {
			discoveryFailure.Store(status)
			out, err := cli("", "writer", "mcp", "--actor", "writer")
			if err == nil || !strings.Contains(out, "discovery") || strings.Contains(out, "sensitive proxy diagnostic") {
				t.Fatalf("unexpected diagnostic for %d: %v %q", status, err, out)
			}
		}
	})
	t.Run("MCP", func(t *testing.T) {
		for _, actor := range []string{"legacy", "reader", "writer"} {
			client := mcp.NewClient(&mcp.Implementation{Name: "knowledge-test", Version: "1"}, nil)
			cmd := exec.CommandContext(ctx, bin, "mcp", "--url", api.URL, "--board", "b", "--actor", actor, "--token-file", filepath.Join(dir, actor))
			before := requests.Load()
			session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
			if err != nil {
				t.Fatalf("%s connect: %v", actor, err)
			}
			defer session.Close()
			list, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			names := []string{}
			for _, tool := range list.Tools {
				if tool.Name == "search_knowledge" && !strings.Contains(tool.Description, "prior findings") {
					t.Fatalf("search tool does not explain when to consult the board: %q", tool.Description)
				}
				if tool.Name == "task_brief" && strings.Contains(tool.Description, "search_knowledge") != (actor != "legacy") {
					t.Fatalf("task-to-finding guidance inconsistent with capabilities: %s", tool.Description)
				}
				if tool.Name == "read_knowledge" && !strings.Contains(tool.Description, "read_board_source") {
					t.Fatalf("missing source reader in finding description: %s", tool.Description)
				}
				names = append(names, tool.Name)
				write := slices.Contains([]string{"reply_to_thread", "save_finding", "link_finding"}, tool.Name)
				if tool.Annotations == nil || tool.Annotations.ReadOnlyHint == write || (write && (!tool.Annotations.IdempotentHint || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint)) {
					t.Fatal("wrong annotations", tool.Name)
				}
			}
			want := []string{"board_context", "list_tasks", "task_brief"}
			if actor != "reader" {
				want = append(want, "reply_to_thread")
			}
			if actor != "legacy" {
				want = append(want, "read_knowledge", "search_knowledge", "read_board_source")
			}
			if actor == "writer" {
				want = append(want, "link_finding", "save_finding")
			}
			slices.Sort(want)
			slices.Sort(names)
			if !slices.Equal(names, want) {
				t.Fatalf("%s tools %v want %v", actor, names, want)
			}
			if requests.Load() != before {
				t.Fatal("discovery performed knowledge operations")
			}
			guide := session.InitializeResult().Instructions
			if strings.Contains(guide, "status update in the task thread") != slices.Contains(names, "reply_to_thread") {
				t.Fatal("posting guidance does not match the agent's tools")
			}
			if actor == "legacy" {
				if strings.Contains(guide, "search_knowledge") {
					t.Fatal(guide)
				}
				continue
			}
			for _, part := range []string{"search_knowledge", "read_knowledge", "read_board_source", "evidence", "cite"} {
				if !strings.Contains(strings.ToLower(guide), part) {
					t.Fatalf("missing %s in instructions %q", part, guide)
				}
			}
			if strings.Contains(guide, "save_finding") != (actor == "writer") {
				t.Fatal(guide)
			}
			call := func(name string, args map[string]any, wantErr bool) string {
				t.Helper()
				out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
				if wantErr && (err != nil || out.IsError) {
					return ""
				}
				if err != nil || out.IsError || wantErr {
					t.Fatalf("%s result=%+v error=%v", name, out, err)
				}
				raw, _ := json.Marshal(out.StructuredContent)
				return string(raw)
			}
			out := call("search_knowledge", map[string]any{"q": "cursor state", "tags": []string{"storage", "paging"}, "channel": "research", "target_kind": "url", "target": sourceURL, "limit": 1, "page_token": "p2"}, false)
			if !strings.Contains(out, `"thread_id":"f1"`) {
				t.Fatal(out)
			}
			out = call("read_knowledge", map[string]any{"thread_id": "f1", "limit": 1, "page_token": "p2"}, false)
			if !strings.Contains(out, `"text":null`) {
				t.Fatal(out)
			}
			out = call("read_board_source", map[string]any{"kind": "task", "target": "t1"}, false)
			if !strings.Contains(out, "Check paging") || !strings.Contains(out, "Check page-token continuity.") || !strings.Contains(out, "source-thread") {
				t.Fatal(out)
			}
			out = call("read_board_source", map[string]any{"kind": "thread", "target": "source-thread", "limit": 1, "page_token": "p2"}, false)
			if !strings.Contains(out, "Observed cursor") || !strings.Contains(out, "Reproduced after restart.") || !strings.Contains(out, `"next_page_token":"p3"`) {
				t.Fatal(out)
			}
			out = call("read_board_source", map[string]any{"kind": "thread", "target": "source-thread", "page_token": "p3"}, false)
			if !strings.Contains(out, `"messages":[]`) || !strings.Contains(out, `"next_page_token":null`) {
				t.Fatal(out)
			}
			before = requests.Load()
			for _, args := range []map[string]any{
				{"kind": "url", "target": sourceURL}, {"kind": "channel", "target": "research"}, {"kind": "finding", "target": "f1"},
				{"kind": "message", "target": "../../other"}, {"kind": "message", "target": "m2", "page_token": "p2"},
				{"kind": "thread", "target": "source-thread", "board_id": "other-board"},
			} {
				call("read_board_source", args, true)
			}
			call("read_knowledge", map[string]any{"thread_id": "../secret"}, true)
			call("search_knowledge", map[string]any{"board_id": "elsewhere"}, true)
			call("search_knowledge", map[string]any{"target_kind": "task"}, true)
			saveArgs := map[string]any{"channel": "research", "title": "Paging", "summary": "Use the cursor.", "tags": []string{"storage", "paging"}, "links": []any{map[string]string{"kind": "url", "target": sourceURL}}, "idempotency_key": "save-key"}
			if actor == "reader" {
				call("save_finding", saveArgs, true)
			} else {
				call("link_finding", map[string]any{"thread_id": "f1", "links": linkBody["links"], "idempotency_key": " key"}, true)
				call("save_finding", map[string]any{"channel": "research", "title": "Paging", "summary": "Use the cursor."}, true)
			}
			if requests.Load() != before {
				t.Fatal("invalid tool call reached Yak")
			}
			if actor == "writer" {
				if out = call("save_finding", saveArgs, false); !strings.Contains(out, `"thread_id":"f1"`) {
					t.Fatal(out)
				}
				call("link_finding", map[string]any{"thread_id": "f1", "links": linkBody["links"], "idempotency_key": "link-key"}, false)
			}
		}
	})
}
