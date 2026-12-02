package main

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dustywusty/yak/sdk/go/yak"
)

type mcpReadKnowledgeInput struct {
	ThreadID string `json:"thread_id" jsonschema:"Finding thread ID from search_knowledge"`
	yak.KnowledgePageOptions
}

type mcpSaveFindingInput struct {
	yak.NewFinding
	IdempotencyKey string `json:"idempotency_key" jsonschema:"Choose a new visible ASCII key for this intended write. Keep it and the same arguments for retries."`
}

type mcpLinkFindingInput struct {
	ThreadID       string                `json:"thread_id" jsonschema:"Finding thread ID from search_knowledge or save_finding"`
	Links          []yak.KnowledgeTarget `json:"links" jsonschema:"One or more sources or related board resources"`
	IdempotencyKey string                `json:"idempotency_key" jsonschema:"Choose a new visible ASCII key for this intended write. Keep it and the same arguments for retries."`
}

func (b mcpBinding) searchKnowledge(ctx context.Context, _ *mcp.CallToolRequest, in yak.KnowledgeSearch) (*mcp.CallToolResult, *yak.FindingPage, error) {
	out, err := b.client.SearchKnowledge(ctx, b.board, in)
	return nil, out, err
}

func (b mcpBinding) readKnowledge(ctx context.Context, _ *mcp.CallToolRequest, in mcpReadKnowledgeInput) (*mcp.CallToolResult, *yak.FindingDiscussion, error) {
	out, err := b.client.ReadKnowledge(ctx, b.board, in.ThreadID, in.KnowledgePageOptions)
	return nil, out, err
}

func (b mcpBinding) saveFinding(ctx context.Context, _ *mcp.CallToolRequest, in mcpSaveFindingInput) (*mcp.CallToolResult, *yak.Finding, error) {
	out, err := b.client.SaveFinding(ctx, b.board, in.NewFinding, in.IdempotencyKey)
	return nil, out, err
}

func (b mcpBinding) linkFinding(ctx context.Context, _ *mcp.CallToolRequest, in mcpLinkFindingInput) (*mcp.CallToolResult, *yak.Finding, error) {
	out, err := b.client.LinkFinding(ctx, b.board, in.ThreadID, in.Links, in.IdempotencyKey)
	return nil, out, err
}
