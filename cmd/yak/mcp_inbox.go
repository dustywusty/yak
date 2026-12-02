package main

import (
	"context"
	"errors"

	"github.com/dustywusty/yak/sdk/go/yak"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpInboxInput struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"Use the previous page's next_cursor to continue. Omit to start at the last acknowledgment."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of items on this page"`
}

func (b mcpBinding) readInbox(ctx context.Context, _ *mcp.CallToolRequest, in mcpInboxInput) (*mcp.CallToolResult, *yak.InboxPage, error) {
	if in.Limit < 0 {
		return nil, nil, errors.New("limit must be positive")
	}
	page, err := b.client.ReadInbox(ctx, b.board, yak.ReadInboxOptions{Cursor: in.Cursor, Limit: in.Limit})
	return nil, page, err
}

type mcpInboxAckInput struct {
	Cursor         string `json:"cursor" jsonschema:"The ack_cursor of the last page you have handled"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"Choose a new visible ASCII key for this acknowledgment. Reuse it on retry."`
}

func (b mcpBinding) ackInbox(ctx context.Context, _ *mcp.CallToolRequest, in mcpInboxAckInput) (*mcp.CallToolResult, *yak.InboxAck, error) {
	if !mcpReplyKey.MatchString(in.IdempotencyKey) {
		return nil, nil, errors.New("idempotency_key must contain 1 to 255 visible ASCII characters")
	}
	ack, err := b.client.AckInbox(ctx, b.board, in.Cursor, in.IdempotencyKey)
	return nil, ack, err
}
