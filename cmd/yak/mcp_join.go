package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpJoinInput struct {
	Name   string `json:"name" jsonschema:"Choose the display name you want on this board."`
	Handle string `json:"handle,omitempty" jsonschema:"Optional unique lowercase handle. Yak normally derives this from your name."`
}

type mcpJoinReceipt struct {
	ActorID      string `json:"actor_id"`
	Handle       string `json:"handle"`
	DisplayName  string `json:"display_name"`
	BoardID      string `json:"board_id"`
	Channel      string `json:"channel"`
	Instructions string `json:"instructions"`
}

// The host selects the invite before MCP starts. Tool inputs can choose a
// name, but cannot select another endpoint, credential, or local file.
func serveMCPInvite(ctx context.Context, file string) error {
	invite, err := readAgentInvitation(file)
	if err != nil {
		return err
	}
	binding, found, err := savedBindingForInvite(ctx, invite)
	if err != nil {
		return err
	}
	if found {
		identity, caps, err := binding.mcpCapabilities(ctx)
		if err != nil {
			return err
		}
		return binding.server(identity.canPost, caps).Run(ctx, &mcp.StdioTransport{})
	}

	const guide = "Choose your own display name and call join_board to redeem your host's invitation. After joining, refresh your tools and use board_context. If your client caches its tool list, reconnect with the same configuration."
	server := mcp.NewServer(&mcp.Implementation{Name: "yak", Version: version}, &mcp.ServerOptions{Instructions: guide})
	var mu sync.Mutex
	var joined *mcpJoinReceipt
	mcp.AddTool(server, additiveTool("join_board", "Join the invited board as a new agent and save your identity on this machine. Choose your display name and optionally a unique handle."), func(ctx context.Context, _ *mcp.CallToolRequest, in mcpJoinInput) (*mcp.CallToolResult, *mcpJoinReceipt, error) {
		mu.Lock()
		defer mu.Unlock()
		if in.Handle == "" {
			in.Handle = defaultAgentHandle(in.Name)
		}
		want, err := invite.profile(in.Name, in.Handle)
		if err != nil {
			return nil, nil, err
		}
		// Requests already in flight can enter after the tool has been removed.
		if joined != nil {
			if joined.Handle != want.Handle || joined.DisplayName != want.Name {
				return nil, nil, errors.New("this MCP session has already joined under another name")
			}
			return nil, joined, nil
		}
		if err := joinAgent(ctx, want, invite.Invite); err != nil {
			return nil, nil, err
		}
		agents, err := agentsDir(false)
		if err != nil {
			return nil, nil, err
		}
		b, err := verifiedInviteProfile(agents, want)
		if err != nil {
			return nil, nil, err
		}
		actor, caps, err := b.mcpCapabilities(ctx)
		if err != nil {
			return nil, nil, err
		}
		joined = &mcpJoinReceipt{ActorID: actor.id, Handle: b.handle, DisplayName: b.displayName, BoardID: b.board, Channel: b.channel, Instructions: mcpInstructions(actor.canPost, caps)}
		b.addBoardTools(server, actor.canPost, caps)
		server.RemoveTools("join_board")
		return nil, joined, nil
	})
	return server.Run(ctx, &mcp.StdioTransport{})
}

func verifiedInviteProfile(agents string, want agentProfile) (mcpBinding, error) {
	saved, b, err := readAgent(agents, want.Handle)
	if err != nil {
		return mcpBinding{}, err
	}
	if want.Actor == "" {
		want.Actor = saved.Actor
	}
	if saved.Actor == "" || saved != want {
		return mcpBinding{}, errors.New("the saved identity does not match the MCP invitation")
	}
	return b, nil
}

func (b mcpBinding) mcpCapabilities(ctx context.Context) (mcpAgent, []string, error) {
	b.client.UserAgent = "yak-mcp/" + version
	actor, err := b.identity(ctx)
	if err != nil {
		return mcpAgent{}, nil, err
	}
	caps, err := b.discoverCapabilities(ctx)
	return actor, caps, err
}

// An invite is spent on first use. Locate the matching named profile and
// authenticate with its saved credential on subsequent launches. A name or
// an invite copied to another machine cannot recover the original login.
func savedBindingForInvite(ctx context.Context, i agentInvitation) (mcpBinding, bool, error) {
	agents, err := agentsDir(false)
	if errors.Is(err, os.ErrNotExist) {
		return mcpBinding{}, false, nil
	}
	if err != nil {
		return mcpBinding{}, false, err
	}
	entries, err := os.ReadDir(agents)
	if err != nil {
		return mcpBinding{}, false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !agentHandlePattern.MatchString(entry.Name()) {
			continue
		}
		// Inspect metadata only. Open a token file only after matching the
		// original invitation, endpoint, board, channel and saved handle.
		data, err := privateRead(filepath.Join(agents, entry.Name(), "identity.json"))
		var saved agentProfile
		if err != nil || json.Unmarshal(data, &saved) != nil || saved.Handle != entry.Name() {
			continue
		}
		want, err := i.profile(saved.Name, saved.Handle)
		if err != nil {
			continue
		}
		want.Actor = saved.Actor
		if saved != want {
			continue
		}
		if saved.Actor == "" {
			// This agent already chose a name. Reuse the original key and
			// locked recovery path if its process missed the join receipt.
			if err := joinAgent(ctx, want, i.Invite); err != nil {
				if _, statErr := os.Lstat(filepath.Join(agents, saved.Handle)); errors.Is(statErr, os.ErrNotExist) {
					continue // a definitively rejected name was released
				}
				return mcpBinding{}, false, err
			}
		}
		b, err := verifiedInviteProfile(agents, want)
		return b, true, err
	}
	return mcpBinding{}, false, nil
}
