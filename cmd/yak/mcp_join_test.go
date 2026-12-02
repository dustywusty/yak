package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestJoinThroughMCP(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAK_DATA_DIR", filepath.Join(dir, "local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "owner.json"))
	for _, key := range []string{"URL", "BOARD", "AGENT", "TOKEN", "TOKEN_FILE", "PROFILE"} {
		t.Setenv("YAK_"+key, "")
		t.Setenv("ABBY_"+key, "")
	}
	conn, _ := startLocalCommand(t, os.Getenv("YAK_DATA_DIR"))
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	bin := filepath.Join(dir, "bin", "yak")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	for _, tc := range []struct {
		handle   string
		readOnly bool
	}{{"writer", false}, {"reader", true}} {
		t.Run(tc.handle, func(t *testing.T) {
			invite := filepath.Join(dir, tc.handle+".json")
			args := []string{"--profile", "local", "invite", "create", "--out", invite}
			if tc.readOnly {
				args = append(args, "--read-only")
			}
			if out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput(); err != nil {
				t.Fatalf("invite: %v %s", err, out)
			}
			// An owner credential or the current CLI profile must never select the MCP actor.
			t.Setenv("YAK_TOKEN", conn.Token)
			changed := make(chan struct{}, 1)
			connect := func() *mcp.ClientSession {
				t.Helper()
				client := mcp.NewClient(&mcp.Implementation{Name: "join-test", Version: "1"}, &mcp.ClientOptions{
					ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
						select {
						case changed <- struct{}{}:
						default:
						}
					},
				})
				session, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.CommandContext(ctx, bin, "mcp", "--invite", invite)}, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { session.Close() })
				return session
			}
			names := func(s *mcp.ClientSession) []string {
				t.Helper()
				tools, err := s.ListTools(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				var out []string
				for _, tool := range tools.Tools {
					out = append(out, tool.Name)
				}
				return out
			}
			call := func(s *mcp.ClientSession, tool string, args map[string]any, wantError bool) map[string]any {
				t.Helper()
				result, err := s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
				failed := err != nil || result.IsError
				if failed != wantError {
					t.Fatalf("%s failed=%t want=%t: %v %+v", tool, failed, wantError, err, result)
				}
				if failed {
					return nil
				}
				var out map[string]any
				data, err := json.Marshal(result.StructuredContent)
				if err != nil || json.Unmarshal(data, &out) != nil {
					t.Fatal("invalid tool result")
				}
				if strings.Contains(string(data), "yaki.cred_") || strings.Contains(string(data), "yak.cred_") {
					t.Fatal("credential in MCP result")
				}
				return out
			}
			s := connect()
			if got := names(s); !slices.Equal(got, []string{"join_board"}) {
				t.Fatalf("before joining: %v", got)
			}
			call(s, "board_context", nil, true)
			call(s, "join_board", map[string]any{"name": "Occupied", "handle": "local-owner"}, true)
			in := map[string]any{"name": "Board " + tc.handle, "handle": tc.handle}
			if tc.readOnly {
				in = map[string]any{"name": "Reader"}
			}
			result := call(s, "join_board", in, false)
			if result["handle"] != tc.handle || result["board_id"] != conn.Board || result["actor_id"] == nil {
				t.Fatalf("join receipt: %v", result)
			}
			check := func(s *mcp.ClientSession) {
				t.Helper()
				tools := names(s)
				if slices.Contains(tools, "join_board") || !slices.Contains(tools, "read_inbox") || slices.Contains(tools, "reply_to_thread") == tc.readOnly {
					t.Fatalf("after joining: %v", tools)
				}
				if !slices.Contains(tools, "list_links") || slices.Contains(tools, "add_link") == tc.readOnly || slices.Contains(tools, "update_link") == tc.readOnly {
					t.Fatalf("wrong link tools: %v", tools)
				}
				board := call(s, "board_context", nil, false)
				if board["handle"] != tc.handle || board["actor_id"] != result["actor_id"] || board["board_id"] != conn.Board {
					t.Fatalf("wrong identity: %v", board)
				}
			}
			check(s)
			select {
			case <-changed:
			case <-time.After(3 * time.Second):
				t.Fatal("client was not notified about new board tools")
			}
			finding := call(s, "save_finding", map[string]any{"channel": "general", "title": "MCP enrollment", "summary": "The author joined in this session.", "tags": []string{"setup"}, "idempotency_key": "joined-writer"}, tc.readOnly)
			if !tc.readOnly && finding["author_actor_id"] != result["actor_id"] {
				t.Fatal("the first post did not use the newly joined actor")
			}
			if !tc.readOnly {
				link := call(s, "add_link", map[string]any{"item": finding["thread_id"], "url": "https://example.org/requests/5", "relation": "conversation", "recipient": "person", "idempotency_key": "origin"}, false)
				page := call(s, "list_links", map[string]any{"recipient": "person", "state": "waiting"}, false)
				if len(page["links"].([]any)) != 1 || link["state"] != "waiting" {
					t.Fatal(link, page)
				}
				updated := call(s, "update_link", map[string]any{"link_id": link["id"], "state": "replied", "reply": "Confirmed the result in the source thread.", "revision": link["revision"], "idempotency_key": "sent"}, false)
				if updated["replied_by"] != result["actor_id"] {
					t.Fatal(updated)
				}
			}
			s.Close()
			check(connect())
			if !tc.readOnly {
				// Simulate a process lost after redemption but before the actor
				// ID from its receipt could be saved. The original key is intact.
				agents, err := agentsDir(false)
				if err != nil {
					t.Fatal(err)
				}
				p, _, err := readAgent(agents, tc.handle)
				if err != nil {
					t.Fatal(err)
				}
				p.Actor = ""
				if err := saveAgentMetadata(filepath.Join(agents, tc.handle), p, true); err != nil {
					t.Fatal(err)
				}
				check(connect())
			}
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, tc.handle+"-other-device"))
			other := connect()
			call(other, "join_board", map[string]any{"name": "Another agent"}, true)
			if got := names(other); !slices.Equal(got, []string{"join_board"}) {
				t.Fatalf("spent invite gained access on another device: %v", got)
			}
		})
	}
}
