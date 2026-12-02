package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dustywusty/yak/sdk/go/yak"
)

func TestOrcaReplyNudges(t *testing.T) {
	const uuid = "12345678-1234-4234-8234-123456789abc"
	session := "orca_session_id:" + uuid
	dir := t.TempDir()
	cli := filepath.Join(dir, "orca")
	log := filepath.Join(dir, "mail")
	places := filepath.Join(dir, "place.json")
	place := fmt.Sprintf(`{"orcaSessionId":%q,"kind":"chat","hostId":"local","paneKey":"tab:leaf"}`, uuid)
	setPlace := func(rows string) {
		t.Helper()
		if err := os.WriteFile(places, []byte(fmt.Sprintf(`{"ok":true,"result":{"orcaSessionId":%q,"kind":"chat","places":[%s]}}`, uuid, rows)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setPlace(place)
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n'agent show') cat %q;;\n'orchestration send') printf '%%s\\n' \"$@\" >> %q; echo '{\"ok\":true,\"result\":{\"messageId\":\"delivered\"}}';;\n*) exit 1;;\nesac\n", places, log)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_AGENT_SESSION_ID", uuid)
	if target, err := verifyOrcaNudgeTarget(t.Context(), cli, session); err != nil || target != session {
		t.Fatalf("chat address %q: %v", target, err)
	}
	setPlace(place + "," + place)
	if _, err := verifyOrcaNudgeTarget(t.Context(), cli, session); err == nil {
		t.Fatal("accepted an ambiguous session")
	}
	setPlace(place)

	var ready, sent atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("nudge attempted %s instead of leaving inbox unread", r.Method)
		}
		switch r.URL.Path {
		case "/v1/server":
			fmt.Fprint(w, `{"capabilities":["yak.inbox"],"limits":{"max_wait_ms":30000}}`)
		case "/v1/boards/b/inbox":
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprint(w, `{"items":[{"source_kind":"reply","message_id":"old"}],"caught_up":true,"next_cursor":"baseline"}`)
			case "baseline":
				if !ready.Load() {
					t.Error("worker was not ready after baseline")
				}
				fmt.Fprint(w, `{"items":[{"source_kind":"mention","message_id":"root"},{"source_kind":"reply","message_id":"m1"},{"source_kind":"reply","message_id":"m2"}],"caught_up":true,"next_cursor":"new"}`)
			case "new":
				sent.Store(true)
				cancel()
			default:
				t.Errorf("unexpected cursor %s", r.URL)
			}
		case "/v1/boards/b/messages/root":
			fmt.Fprint(w, `{"id":"root","is_root":true,"author_actor_id":"other","text":"untrusted private text"}`)
		default:
			t.Errorf("unexpected request: %s", r.URL)
		}
	}))
	defer api.Close()
	b := mcpBinding{client: yak.New(api.URL, "test-private-token"), board: "b", handle: "test-agent", actor: "actor"}
	_ = runOrcaNudges(ctx, b, cli, session, func() { ready.Store(true) })
	args, err := os.ReadFile(log)
	if err != nil || !sent.Load() || strings.Count(string(args), "orchestration\n") != 1 || !strings.Contains(string(args), session) || !strings.Contains(string(args), "--agent test-agent --board b inbox") || strings.Contains(string(args), "private") {
		t.Fatalf("unexpected delivery: %q (%v)", args, err)
	}
}
