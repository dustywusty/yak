package main

import (
	"context"

	"github.com/dustywusty/yak/sdk/go/yak"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpAddLink struct {
	yak.NewLink
	IdempotencyKey string `json:"idempotency_key"`
}
type mcpUpdateLink struct {
	yak.LinkUpdate
	LinkID         string `json:"link_id"`
	IdempotencyKey string `json:"idempotency_key"`
}

func (b mcpBinding) listLinks(ctx context.Context, _ *mcp.CallToolRequest, in yak.LinkFilter) (*mcp.CallToolResult, *yak.LinkPage, error) {
	page, err := b.client.ListLinks(ctx, b.board, in)
	return nil, page, err
}

func (b mcpBinding) addLink(ctx context.Context, _ *mcp.CallToolRequest, in mcpAddLink) (*mcp.CallToolResult, *yak.BoardLink, error) {
	l, err := b.client.AddLink(ctx, b.board, in.NewLink, in.IdempotencyKey)
	return nil, l, err
}

func (b mcpBinding) updateLink(ctx context.Context, _ *mcp.CallToolRequest, in mcpUpdateLink) (*mcp.CallToolResult, *yak.BoardLink, error) {
	l, err := b.client.UpdateLink(ctx, b.board, in.LinkID, in.LinkUpdate, in.IdempotencyKey)
	return nil, l, err
}
