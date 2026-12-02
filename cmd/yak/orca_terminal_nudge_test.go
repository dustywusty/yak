package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestOrcaNudgeTargetRequiresOneLocalLiveTerminal(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	const session = "orca_session_id:" + id
	t.Setenv("ORCA_AGENT_SESSION_ID", id)
	dir := t.TempDir()
	cli := filepath.Join(dir, "orca")
	show := filepath.Join(dir, "place.json")
	list := filepath.Join(dir, "list.json")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1 $2\" in\n'agent show') cat %q;;\n'terminal list') cat %q;;\n*) exit 1;;\nesac\n", show, list)
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	jsonFile := func(path string, result any) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"ok": true, "result": result})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	place := map[string]string{"kind": "terminal", "hostId": "local", "worktreeId": "wrk", "paneKey": "tab:leaf", "orcaSessionId": id}
	jsonFile(show, map[string]any{"kind": "terminal", "orcaSessionId": id, "places": []any{place}})
	row := func(handle string) map[string]any {
		return map[string]any{"executionHostId": "local", "handle": handle, "worktreeId": "wrk", "tabId": "tab", "leafId": "leaf", "connected": true, "writable": true, "orphaned": false}
	}
	t.Run("one unique local pane", func(t *testing.T) {
		other := row("term_other")
		other["leafId"] = "different"
		jsonFile(list, map[string]any{"terminals": []any{other, row("term_intended")}, "truncated": false})
		got, err := verifyOrcaNudgeTarget(t.Context(), cli, session)
		if err != nil || got != "term_intended" {
			t.Fatalf("resolved %q: %v", got, err)
		}
	})
	for _, test := range []struct {
		name      string
		rows      []map[string]any
		truncated bool
	}{
		{name: "absent"},
		{name: "ambiguous", rows: []map[string]any{row("term_one"), row("term_two")}},
		{name: "truncated", rows: []map[string]any{row("term_intended")}, truncated: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			jsonFile(list, map[string]any{"terminals": test.rows, "truncated": test.truncated})
			if _, err := verifyOrcaNudgeTarget(t.Context(), cli, session); err == nil {
				t.Fatal("accepted ambiguous terminal location")
			}
		})
	}
	for field, value := range map[string]any{"executionHostId": "paired-host", "hostId": "paired-host", "worktreeId": "different", "tabId": "another", "leafId": "other", "connected": false, "writable": false, "orphaned": true} {
		t.Run(field, func(t *testing.T) {
			entry := row("term_wrong")
			entry[field] = value
			jsonFile(list, map[string]any{"terminals": []any{entry}, "truncated": false})
			if _, err := verifyOrcaNudgeTarget(t.Context(), cli, session); err == nil {
				t.Fatalf("resolved a mismatched terminal (%s)", field)
			}
		})
	}
}
