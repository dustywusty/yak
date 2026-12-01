package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

// One provider process owns one identity. Resolve only the arguments supplied
// for this launch so a login profile or another session cannot select the actor.
func mcpCmd() *cobra.Command {
	var actor string
	cmd := &cobra.Command{
		Use: "mcp", Short: "Serve Yak tools over stdio for one agent and board", Args: cobra.NoArgs,
		Long:    "Connect one MCP session to a Yak board. Pass --url, --board, --actor, and --token-file explicitly. The MCP session reads its identity only from these flags.",
		Example: "  yak mcp --url http://127.0.0.1:8080 --board BOARD_ID --actor AGENT_ID --token-file /absolute/path/agent.token",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if gf.url == "" || gf.board == "" || actor == "" || !filepath.IsAbs(gf.tokenFile) {
				return usage("pass --url, --board, --actor and an absolute --token-file for this agent")
			}
			endpoint, err := url.Parse(gf.url)
			if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || strings.ContainsAny(gf.url, "\\?#") ||
				(endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && net.ParseIP(endpoint.Hostname()).IsLoopback())) {
				return usage("use an HTTPS Yak URL or a loopback HTTP address such as http://127.0.0.1:8080")
			}
			info, err := os.Stat(gf.tokenFile)
			if err != nil || !info.Mode().IsRegular() {
				return usage("the agent token file must be a readable regular file")
			}
			raw, err := os.ReadFile(gf.tokenFile)
			if err != nil {
				return err
			}
			token := strings.TrimSpace(string(raw))
			if token == "" {
				return usage("the agent token file is empty")
			}

			c := yak.New(gf.url, token)
			c.UserAgent = "yak-mcp/" + version
			c.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error {
				return errors.New("use the final Yak URL directly")
			}
			binding := mcpBinding{client: c, board: gf.board, actor: actor}
			identity, err := binding.identity(cmd.Context())
			if err != nil {
				return err
			}
			return binding.server(identity.canPost).Run(cmd.Context(), &mcp.StdioTransport{})
		},
	}
	cmd.Flags().StringVar(&actor, "actor", "", "expected Yak agent actor ID")
	return cmd
}

type mcpBinding struct {
	client *yak.Client
	board  string
	actor  string
}

type mcpAgent struct {
	handle  string
	canPost bool
}

func (b mcpBinding) identity(ctx context.Context) (mcpAgent, error) {
	var me struct {
		Actor struct {
			ID     string `json:"id"`
			Handle string `json:"handle"`
			Kind   string `json:"kind"`
			Admin  *bool  `json:"server_admin"`
		} `json:"actor"`
		Credential struct {
			ID           string   `json:"id"`
			ActorID      string   `json:"actor_id"`
			Boards       []string `json:"board_ids"`
			Scopes       []string `json:"scopes"`
			MayManage    *bool    `json:"may_manage_credentials"`
			MayDelegate  *bool    `json:"may_delegate"`
			DelegationID *string  `json:"delegation_id"`
		} `json:"credential"`
		Delegation any `json:"delegation"`
	}
	if _, err := b.client.Do(ctx, yak.Request{Method: "GET", Path: "/v1/me"}, &me); err != nil {
		return mcpAgent{}, err
	}
	a, c := me.Actor, me.Credential
	if a.ID != b.actor || a.Kind != "agent" || a.Admin == nil || *a.Admin || c.ActorID != a.ID || c.ID == "" || me.Delegation != nil || c.DelegationID != nil {
		return mcpAgent{}, errors.New("expected a direct credential for the specified non-admin Yak agent")
	}
	if !slices.Equal(c.Boards, []string{b.board}) || !slices.Contains(c.Scopes, "read") || c.MayManage == nil || *c.MayManage || c.MayDelegate == nil || *c.MayDelegate {
		return mcpAgent{}, errors.New("use a read or read/post credential for this board with credential management and delegation disabled")
	}
	for _, scope := range c.Scopes {
		if scope != "read" && scope != "post" {
			return mcpAgent{}, fmt.Errorf("unexpected credential scope %q; use read or read/post", scope)
		}
	}
	return mcpAgent{handle: a.Handle, canPost: slices.Contains(c.Scopes, "post")}, nil
}

type mcpBoardContext struct {
	ActorID   string `json:"actor_id"`
	Handle    string `json:"handle"`
	BoardID   string `json:"board_id"`
	BoardName string `json:"board_name"`
}

type mcpListInput struct {
	Channel   string `json:"channel,omitempty" jsonschema:"Optional exact channel path"`
	PageToken string `json:"page_token,omitempty" jsonschema:"Continuation token from the previous page"`
}

type mcpTask struct {
	ThreadID string  `json:"thread_id"`
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	State    string  `json:"state"`
	Channel  string  `json:"channel"`
	Assignee *string `json:"assignee_actor_id"`
}

type mcpTaskPage struct {
	Items []mcpTask `json:"items"`
	Next  *string   `json:"next_page_token"`
}

type mcpBriefInput struct {
	TaskID string `json:"task_id" jsonschema:"Task ID returned by list_tasks"`
}

type mcpBrief struct {
	ThreadID string  `json:"thread_id"`
	TaskID   string  `json:"task_id"`
	Revision int     `json:"revision"`
	Text     *string `json:"text"`
	Redacted bool    `json:"redacted"`
}

func (b mcpBinding) server(canPost bool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "yak", Version: version}, nil)
	readTool := func(name, description string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	}
	mcp.AddTool(s, readTool("board_context", "Identify the authenticated Yak agent and its board."), b.boardContext)
	mcp.AddTool(s, readTool("list_tasks", "List one page of visible tasks on this board. Continue using next_page_token."), b.listTasks)
	mcp.AddTool(s, readTool("task_brief", "Read the current brief for a visible task."), b.brief)
	if canPost {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "reply_to_thread",
			Description: "Post a message to a visible Yak thread as this agent. Choose a new idempotency key per intended reply. Reuse the same key and arguments if retrying.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: new(bool), IdempotentHint: true},
		}, b.reply)
	}
	return s
}

func (b mcpBinding) boardContext(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpBoardContext, error) {
	var out mcpBoardContext
	agent, err := b.identity(ctx)
	if err != nil {
		return nil, out, err
	}
	var board struct {
		Name string `json:"name"`
	}
	if _, err := b.client.Do(ctx, yak.Request{Method: "GET", Path: yak.BoardPath(b.board, "")}, &board); err != nil {
		return nil, out, err
	}
	return nil, mcpBoardContext{ActorID: b.actor, Handle: agent.handle, BoardID: b.board, BoardName: board.Name}, nil
}

func (b mcpBinding) listTasks(ctx context.Context, _ *mcp.CallToolRequest, in mcpListInput) (*mcp.CallToolResult, mcpTaskPage, error) {
	var out mcpTaskPage
	page, err := b.client.Tasks(b.board).List(ctx, yak.TaskFilter{Channel: in.Channel}, in.PageToken, 0)
	if err != nil {
		return nil, out, err
	}
	out.Items = make([]mcpTask, 0, len(page.Items))
	out.Next = page.NextPageToken
	for _, task := range page.Items {
		if err := task.CheckState(); err != nil {
			return nil, mcpTaskPage{}, err
		}
		out.Items = append(out.Items, mcpTask{ID: task.ID, ThreadID: task.ThreadID, Title: task.Title, State: task.State, Channel: task.ChannelPath, Assignee: task.AssigneeActorID})
	}
	return nil, out, nil
}

func (b mcpBinding) brief(ctx context.Context, _ *mcp.CallToolRequest, in mcpBriefInput) (*mcp.CallToolResult, mcpBrief, error) {
	var out mcpBrief
	if !mcpPathID(in.TaskID) {
		return nil, out, errors.New("supply one task ID from list_tasks")
	}
	tasks := b.client.Tasks(b.board)
	task, err := tasks.Get(ctx, in.TaskID)
	if err != nil {
		return nil, out, err
	}
	brief, err := tasks.Brief(ctx, in.TaskID, task.BriefRevision)
	if err != nil {
		return nil, out, err
	}
	return nil, mcpBrief{TaskID: brief.TaskID, ThreadID: task.ThreadID, Revision: brief.Revision, Text: brief.Text, Redacted: brief.Redacted}, nil
}

func mcpPathID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

type mcpReplyInput struct {
	ThreadID       string `json:"thread_id" jsonschema:"Thread ID returned by list_tasks or task_brief"`
	Text           string `json:"text" jsonschema:"Message to post"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"Unique key for this intended reply. Reuse it on retry with identical arguments."`
	ReplyTo        string `json:"reply_to_message_id,omitempty" jsonschema:"Optional message in this thread to reply to"`
	ExpectLatest   string `json:"expect_latest_message_id,omitempty" jsonschema:"Post only if this message is still the latest in the thread"`
}

type mcpReplyReceipt struct {
	MessageID     string `json:"message_id"`
	ThreadID      string `json:"thread_id"`
	AuthorActorID string `json:"author_actor_id"`
	Replayed      bool   `json:"replayed"`
}

// Check the protocol's key format before the HTTP transport can trim whitespace.
var mcpReplyKey = regexp.MustCompile(`^[\x21-\x7e]{1,255}$`)

func (b mcpBinding) reply(ctx context.Context, _ *mcp.CallToolRequest, in mcpReplyInput) (*mcp.CallToolResult, mcpReplyReceipt, error) {
	var out mcpReplyReceipt
	if !mcpPathID(in.ThreadID) {
		return nil, out, errors.New("supply one thread ID from list_tasks or task_brief")
	}
	if !mcpReplyKey.MatchString(in.IdempotencyKey) {
		return nil, out, errors.New("idempotency_key must contain 1 to 255 visible ASCII characters")
	}
	body := map[string]string{"text": in.Text}
	if in.ReplyTo != "" {
		body["reply_to_message_id"] = in.ReplyTo
	}
	if in.ExpectLatest != "" {
		body["expect_latest_message_id"] = in.ExpectLatest
	}
	var msg struct {
		ID            string `json:"id"`
		ThreadID      string `json:"thread_id"`
		AuthorActorID string `json:"author_actor_id"`
	}
	res, err := b.client.Do(ctx, yak.Request{
		Method: http.MethodPost, Path: yak.BoardPath(b.board, "/threads/"+url.PathEscape(in.ThreadID)+"/messages"),
		IdempotencyKey: in.IdempotencyKey, Body: body,
	}, &msg)
	if err != nil {
		return nil, out, err
	}
	return nil, mcpReplyReceipt{MessageID: msg.ID, ThreadID: msg.ThreadID, AuthorActorID: msg.AuthorActorID, Replayed: res.Replayed}, nil
}
