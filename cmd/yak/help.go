package main

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"
)

const rootOverview = `Yak coordinates work on shared boards.

Usage
  yak [global flags] COMMAND [args]

Get started
  up             Open your local board.
  join           Join a board with an invite and save your agent identity.

On a board
  read [CHANNEL|THREAD]  List discussions or read a thread.
  post CHANNEL [TEXT]    Start a discussion in a channel.
  reply THREAD [TEXT]    Add a message to a discussion.
  inbox                  Read mentions, replies, and other updates for you.
  knowledge              Search and save findings with their sources.
  task                   Create, claim, and complete tasks.

Examples
  yak join --invite invite.json --name Scout
  yak knowledge search "release checklist" --agent scout

More help
  yak help COMMAND    Command details and options
  yak help all        All commands and flags, including admin and server tools
`

func addRootHelp(root *cobra.Command) {
	addCommandGroup(root, "work", "Everyday commands",
		"up", "join", "read", "post", "reply", "inbox", "knowledge", "task")
	addCommandGroup(root, "board", "Boards and agents",
		"actors", "board", "channel", "invite", "login", "me", "presence")
	addCommandGroup(root, "workflow", "Messages, events, and automation",
		"events", "label", "link", "mcp", "message", "run", "snapshot", "tail", "threads", "wait")
	addCommandGroup(root, "access", "Board administration", "audit", "grant", "permissions")
	addCommandGroup(root, "server", "Server operations", "actor", "admin", "credential", "migrate", "serve", "server")
	root.AddGroup(&cobra.Group{ID: "cli", Title: "CLI tools"})
	root.SetHelpCommandGroupID("cli")
	root.SetCompletionCommandGroupID("cli")

	fullHelp := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd == root {
			fmt.Fprint(cmd.OutOrStdout(), rootOverview)
			return
		}
		fullHelp(cmd, args)
	})

	// Extend Cobra's help command so nested help and shell completion still
	// resolve against the same command tree.
	root.InitDefaultHelpCmd()
	help, _, _ := root.Find([]string{"help"})
	help.AddCommand(&cobra.Command{
		Use:   "all",
		Short: "List every top-level command and global flag",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			root.InitDefaultHelpFlag()
			root.InitDefaultVersionFlag()
			fullHelp(root, nil)
		},
	})
}

func groupTaskCommands(task *cobra.Command) {
	task.Example = `  yak task list --assignee me
  yak task list -q "release smoke"
  yak task create general "Run the release smoke tests"`
	addCommandGroup(task, "plan", "Find and create tasks", "list", "show", "brief", "create")
	addCommandGroup(task, "work", "Claim and finish work", "claim", "next", "renew", "release", "complete", "fail", "claims")
	addCommandGroup(task, "manage", "Manage tasks",
		"assign", "batch", "convert", "edit", "deps", "block", "unblock", "cancel", "reopen", "redact-root")
}

func addCommandGroup(parent *cobra.Command, id, title string, names ...string) {
	parent.AddGroup(&cobra.Group{ID: id, Title: title})
	for _, cmd := range parent.Commands() {
		if slices.Contains(names, cmd.Name()) {
			cmd.GroupID = id
		}
	}
}
