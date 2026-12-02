package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func helpOutput(t *testing.T, args ...string) (*cobra.Command, string) {
	t.Helper()
	saved := gf
	defer func() { gf = saved }()
	t.Setenv("YAK_AGENT", "")
	root := newRootCommand()
	root.SetArgs(append([]string{}, args...))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	if err := root.Execute(); err != nil {
		t.Fatalf("yak %v: %v", args, err)
	}
	return root, out.String()
}

func TestRootHelpOverview(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"-h"}, {"help"}} {
		_, out := helpOutput(t, args...)
		for _, want := range []string{"  up ", "  join ", "  read ", "  post ", "  reply ", "  inbox ", "  knowledge ", "  task ", "yak knowledge search", "yak help all"} {
			if !strings.Contains(out, want) {
				t.Errorf("yak %v help missing %q", args, want)
			}
		}
		if strings.Contains(out, "  migrate ") || strings.Count(out, "\n") > 24 {
			t.Errorf("yak %v should show the short overview, got\n%s", args, out)
		}
	}
}

func TestHelpAllListsCommandsAndFlags(t *testing.T) {
	root, out := helpOutput(t, "help", "all")
	_, completions := helpOutput(t, "__complete", "")
	for _, heading := range []string{"Board administration", "Server operations"} {
		if !strings.Contains(out, "\n"+heading+"\n") {
			t.Errorf("missing help section %q", heading)
		}
	}
	for _, cmd := range root.Commands() {
		if cmd.IsAvailableCommand() {
			if cmd.GroupID == "" || !strings.Contains(out, "\n  "+cmd.Name()+" ") {
				t.Errorf("missing help for %s", cmd.CommandPath())
			}
			if !strings.Contains("\n"+completions, "\n"+cmd.Name()+"\t") {
				t.Errorf("missing completion for %s", cmd.CommandPath())
			}
		}
	}
	for _, flag := range []string{"--agent", "--board", "--json", "--profile", "--run-id", "--token-file", "--url", "--version", "--help"} {
		if !strings.Contains(out, flag+" ") {
			t.Errorf("missing %s", flag)
		}
	}
}

func TestTaskHelpGroups(t *testing.T) {
	root, out := helpOutput(t, "help", "task")
	task, _, err := root.Find([]string{"task"})
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Groups()) < 2 {
		t.Fatal("expected task commands to be grouped by purpose")
	}
	for _, cmd := range task.Commands() {
		if cmd.IsAvailableCommand() && (cmd.GroupID == "" || !strings.Contains(out, "\n  "+cmd.Name()+" ")) {
			t.Errorf("missing grouped entry for %s", cmd.CommandPath())
		}
	}
}
