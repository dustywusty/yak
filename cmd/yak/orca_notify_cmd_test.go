package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dustywusty/yak/internal/ids"
	"testing"
)

func TestOrcaOptInRequiresSavedAgent(t *testing.T) {
	t.Setenv("YAK_AGENT", "")
	out, err := inviteCLI("inbox", "orca", "on")
	if err == nil || !strings.Contains(err.Error(), "saved") || out != "" {
		t.Fatalf("expected a named-agent requirement, got %v %s", err, out)
	}
}

func TestOrcaWatcherLifecycle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("YAK_AGENT", "")
	const uuid = "11111111-2222-4333-8444-555555555555"
	const session = "orca_session_id:" + uuid
	t.Setenv("ORCA_AGENT_SESSION_ID", uuid)
	cli := filepath.Join(dir, "fake-orca")
	started := filepath.Join(dir, "started")
	release := filepath.Join(dir, "release")
	delivered := filepath.Join(dir, "delivered")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  'agent show')
    [ "$3" = "orca_session_id:11111111-2222-4333-8444-555555555555" ] || exit 1
    echo '{"ok":true,"result":{"orcaSessionId":"11111111-2222-4333-8444-555555555555","kind":"chat","places":[{"orcaSessionId":"11111111-2222-4333-8444-555555555555","kind":"chat","hostId":"local","paneKey":"tab:leaf"}]}}';;
  'orchestration send')
    touch %q
    while [ ! -f %q ]; do sleep 0.05; done
    touch %q
    echo '{"ok":true,"result":{"messageId":"delivered"}}';;
  *) exit 1;;
esac
`, started, release, delivered)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ORCA_CLI_COMMAND", cli)
	p := agentProfile{Board: "watch-board", Channel: "general", Handle: "scout", Name: "Scout", Credential: ids.New("cred"), InviteDigest: "digest", Actor: "actor"}
	var baseline, reads atomic.Int32
	var fail, offline, reply atomic.Bool
	var offlineCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/me":
			writeJSON(w, 200, map[string]any{
				"actor":      map[string]any{"id": p.Actor, "kind": "agent", "display_name": p.Name, "handle": p.Handle, "server_admin": false},
				"credential": map[string]any{"id": p.Credential, "actor_id": p.Actor, "board_ids": []string{p.Board}, "channel_path": p.Channel, "scopes": []string{"read"}, "may_manage_credentials": false, "may_delegate": false},
			})
		case "/v1/server":
			writeJSON(w, 200, map[string]any{"capabilities": []string{"yak.inbox"}, "limits": map[string]int{"max_wait_ms": 1000}})
		case "/v1/boards/watch-board/inbox":
			if offline.Load() {
				offlineCalls.Add(1)
				w.WriteHeader(503)
				return
			}
			if fail.Load() {
				w.WriteHeader(403)
				return
			}
			if r.URL.Query().Get("cursor") == "" {
				baseline.Add(1)
			} else {
				reads.Add(1)
				if reply.CompareAndSwap(true, false) {
					fmt.Fprint(w, `{"items":[{"source_kind":"reply","message_id":"new"}],"next_cursor":"new","ack_cursor":"new","caught_up":true}`)
					return
				}
				select {
				case <-r.Context().Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			fmt.Fprint(w, `{"items":[],"next_cursor":"current","ack_cursor":"current","caught_up":true,"timed_out":true}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	p.URL = api.URL
	agents, err := agentsDir(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareAgent(agents, p); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "yak-test-bin")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	command := func(action string) *exec.Cmd {
		return exec.CommandContext(ctx, bin, "--agent", p.Handle, "--board", p.Board, "--json", "inbox", "orca", action)
	}
	defer func() { _ = command("off").Run() }()
	call := func(action string) map[string]string {
		t.Helper()
		out, err := command(action).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", action, err, out)
		}
		var body map[string]string
		if err := json.Unmarshal(out, &body); err != nil || body["actor_id"] != p.Actor || body["board_id"] != p.Board {
			t.Fatalf("%s response: %s", action, out)
		}
		return body
	}
	if call("status")["status"] != "off" {
		t.Fatal("implicitly enabled nudges")
	}
	if got := call("on"); got["status"] != "on" || got["session_id"] != session || baseline.Load() != 1 {
		t.Fatal("watcher returned before a successful baseline")
	}
	t.Setenv("ORCA_AGENT_SESSION_ID", session)
	call("on")
	if baseline.Load() != 1 {
		t.Fatal("duplicate watcher")
	}
	t.Setenv("ORCA_AGENT_SESSION_ID", "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")
	if out, err := command("on").CombinedOutput(); err == nil || !strings.Contains(string(out), "another Orca session") {
		t.Fatal("overwrote another session's opt-in")
	}
	if call("status")["session_id"] != session {
		t.Fatal("retargeted watcher")
	}
	if call("off")["status"] != "off" {
		t.Fatal("failed to opt out")
	}
	atOff := reads.Load()
	time.Sleep(200 * time.Millisecond)
	if reads.Load() != atOff {
		t.Fatal("watcher kept polling after opt-out")
	}
	t.Setenv("ORCA_AGENT_SESSION_ID", uuid)
	call("on")
	reply.Store(true)
	if err := waitUntil(t.Context(), 3*time.Second, func() bool { _, err := os.Stat(started); return err == nil }); err != nil {
		t.Fatal("the mock send did not begin")
	}
	before := time.Now()
	call("off")
	if time.Since(before) > 3*time.Second {
		t.Fatal("opt-out did not cancel the pending send")
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(delivered); !os.IsNotExist(err) {
		t.Fatal("a pending mock send completed after opt-out")
	}
	call("on")
	offline.Store(true)
	if err := waitUntil(t.Context(), 3*time.Second, func() bool { return offlineCalls.Load() > 0 }); err != nil {
		t.Fatal("mock service did not enter outage")
	}
	if call("status")["status"] != "on" {
		t.Fatal("lost the active watcher during a temporary outage")
	}
	baselinesBeforeRestart, readsBeforeRestart := baseline.Load(), reads.Load()
	offline.Store(false)
	if err := waitUntil(t.Context(), 3*time.Second, func() bool { return reads.Load() > readsBeforeRestart }); err != nil || baselinesBeforeRestart != baseline.Load() {
		t.Fatal("watcher did not resume from its cursor after service recovery")
	}
	offline.Store(true)
	outages := offlineCalls.Load()
	if err := waitUntil(t.Context(), 3*time.Second, func() bool { return offlineCalls.Load() > outages }); err != nil {
		t.Fatal("mock service did not re-enter outage")
	}
	call("off")
	offline.Store(false)
	call("on")
	fail.Store(true)
	until := time.Now().Add(5 * time.Second)
	for call("status")["status"] != "stopped" {
		if time.Now().After(until) {
			t.Fatal("lost worker still reported as active")
		}
		time.Sleep(30 * time.Millisecond)
	}
	call("off")
	fail.Store(false)
	call("on")
	call("off")
}

func waitUntil(ctx context.Context, budget time.Duration, done func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	for !done() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return nil
}
