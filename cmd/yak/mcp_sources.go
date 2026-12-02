package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dustywusty/yak/sdk/go/yak"
)

type mcpSourceInput struct {
	Kind   string `json:"kind" jsonschema:"Cited board source kind: message, thread, or task"`
	Target string `json:"target" jsonschema:"Board resource ID from the cited link"`
	yak.KnowledgePageOptions
}

type mcpSourceMessage struct {
	ID            string     `json:"id"`
	ThreadID      string     `json:"thread_id"`
	AuthorActorID string     `json:"author_actor_id"`
	ChannelPath   string     `json:"channel_path"`
	CreatedAt     time.Time  `json:"created_at"`
	EditedAt      *time.Time `json:"edited_at,omitempty"`
	ReplyTo       *string    `json:"reply_to_message_id,omitempty"`
	Text          *string    `json:"text" jsonschema:"Text of the post, or null when deleted"`
}

type mcpSourceThread struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	ChannelPath   string `json:"channel_path"`
	RootMessageID string `json:"root_message_id"`
}

type mcpBoardSource struct {
	Kind          string             `json:"kind"`
	Message       *mcpSourceMessage  `json:"message,omitempty"`
	Thread        *mcpSourceThread   `json:"thread,omitempty"`
	Messages      []mcpSourceMessage `json:"messages,omitzero"`
	Task          *mcpTask           `json:"task,omitempty"`
	Brief         *mcpBrief          `json:"brief,omitempty"`
	NextPageToken *string            `json:"next_page_token"`
}

func (b mcpBinding) readBoardSource(ctx context.Context, _ *mcp.CallToolRequest, in mcpSourceInput) (*mcp.CallToolResult, mcpBoardSource, error) {
	out := mcpBoardSource{Kind: in.Kind}
	switch in.Kind {
	case "finding":
		return nil, out, errors.New("use read_knowledge with the finding's thread_id")
	case "channel":
		return nil, out, errors.New("use search_knowledge with channel set to the channel path")
	case "url":
		return nil, out, errors.New("open external URLs with the source reader authorized by your caller")
	}
	if !mcpPathID(in.Target) {
		return nil, out, errors.New("supply one cited board resource ID")
	}
	if in.Kind != "thread" && (in.Limit != 0 || in.PageToken != "") {
		return nil, out, errors.New("limit and page_token apply only to threads")
	}
	switch in.Kind {
	case "task":
		task, brief, err := b.taskAndBrief(ctx, in.Target)
		if err != nil {
			return nil, out, err
		}
		if err := task.CheckState(); err != nil {
			return nil, out, err
		}
		view := taskMetadata(task)
		out.Task, out.Brief = &view, &brief
	case "message":
		var msg mcpSourceMessage
		_, err := b.client.Do(ctx, yak.Request{Method: http.MethodGet, Path: yak.BoardPath(b.board, "/messages/"+url.PathEscape(in.Target))}, &msg)
		if err != nil {
			return nil, out, err
		}
		out.Message = &msg
	case "thread":
		if in.Limit < 0 {
			return nil, out, errors.New("limit must be positive")
		}
		path := yak.BoardPath(b.board, "/threads/"+url.PathEscape(in.Target))
		var view struct {
			Thread mcpSourceThread `json:"thread"`
		}
		if _, err := b.client.Do(ctx, yak.Request{Method: http.MethodGet, Path: path}, &view); err != nil {
			return nil, out, err
		}
		q := url.Values{}
		if in.Limit > 0 {
			q.Set("limit", strconv.Itoa(in.Limit))
		}
		if in.PageToken != "" {
			q.Set("page_token", in.PageToken)
		}
		var page struct {
			Messages      []mcpSourceMessage `json:"messages"`
			NextPageToken *string            `json:"next_page_token"`
		}
		if _, err := b.client.Do(ctx, yak.Request{Method: http.MethodGet, Path: path + "/messages", Query: q}, &page); err != nil {
			return nil, out, err
		}
		out.Thread, out.Messages, out.NextPageToken = &view.Thread, page.Messages, page.NextPageToken
	default:
		return nil, out, errors.New("kind must be message, thread, or task")
	}
	return nil, out, nil
}
