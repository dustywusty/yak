package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

const projectDirectory = "/local/directory"

type directoryBoard struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Joined bool   `json:"joined"`
}

func (b mcpBinding) hasLocalEndpoint() bool {
	u, err := url.Parse(b.client.BaseURL)
	return err == nil && (net.ParseIP(u.Hostname()).IsLoopback() || isBoardAlias(b.client.BaseURL)) && (u.Path == "" || u.Path == "/")
}

func verifiedAgentBinding(ctx context.Context, board string) (mcpBinding, mcpAgent, error) {
	home, err := savedAgentBinding()
	if err != nil {
		return mcpBinding{}, mcpAgent{}, err
	}
	identity, err := home.identity(ctx)
	if err != nil {
		return mcpBinding{}, mcpAgent{}, err
	}
	if board == "" || board == home.board {
		return home, identity, nil
	}
	if !mcpPathID(board) || !home.hasLocalEndpoint() {
		return mcpBinding{}, mcpAgent{}, usage("select a project board at the local Yak endpoint")
	}

	var binding mcpBinding
	var agent mcpAgent
	err = withAgentBoardCache(home.handle, board, func(path string) error {
		binding, agent, err = projectBinding(ctx, home, identity, board, path)
		return err
	})
	return binding, agent, err
}

// Use the saved handle's private directory as a lock across CLI and MCP
// processes. A concurrent launch or join cannot publish an older token over a
// newer one. The filename treats the server's board ID as opaque data.
func withAgentBoardCache(handle, board string, fn func(path string) error) error {
	agents, err := agentsDir(false)
	if err != nil {
		return err
	}
	dir := filepath.Join(agents, handle)
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return fn(filepath.Join(dir, fmt.Sprintf("board-%x.token", sha256.Sum256([]byte(board)))))
}

func projectTokenBinding(home mcpBinding, board, token string) (mcpBinding, error) {
	parts := credentialParts.FindStringSubmatch(token)
	if len(parts) == 0 || !strings.HasPrefix(token, "yak.") || parts[1] == home.credential {
		return mcpBinding{}, errors.New("invalid project credential")
	}
	b := home
	b.board, b.channel, b.credential = board, "general", parts[1]
	b.client = credentialClient(home.client.BaseURL, token)
	return b, nil
}

func projectBinding(ctx context.Context, home mcpBinding, original mcpAgent, board, path string) (mcpBinding, mcpAgent, error) {
	verify := func(b mcpBinding) (mcpAgent, error) {
		a, err := b.identity(ctx)
		if err == nil && a.canPost && !original.canPost {
			return mcpAgent{}, errors.New("the project credential exceeds the original agent's read-only access")
		}
		return a, err
	}
	raw, err := privateRead(path)
	if err == nil {
		b, err := projectTokenBinding(home, board, strings.TrimSpace(string(raw)))
		if err != nil {
			return mcpBinding{}, mcpAgent{}, err
		}
		a, err := verify(b)
		var problem *yak.Problem
		// Expired or revoked tokens may be renewed from a verified original.
		// Mismatched bindings, permission changes and network failures fail closed.
		if !errors.As(err, &problem) || problem.Status != http.StatusUnauthorized {
			return b, a, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return mcpBinding{}, mcpAgent{}, err
	}

	var issued struct {
		Token      string        `json:"token"`
		Credential mcpCredential `json:"credential"`
	}
	r := yak.Request{Method: http.MethodPost, Path: projectDirectory + "/" + url.PathEscape(board) + "/access"}
	if _, err := home.client.Do(ctx, r, &issued); err != nil {
		return mcpBinding{}, mcpAgent{}, inviteHTTPError("request project access", err)
	}
	b, err := projectTokenBinding(home, board, issued.Token)
	if err != nil {
		return mcpBinding{}, mcpAgent{}, err
	}
	if err := b.validateCredential(issued.Credential); err != nil {
		return mcpBinding{}, mcpAgent{}, err
	}
	a, err := verify(b)
	if err != nil {
		return mcpBinding{}, mcpAgent{}, err
	}
	if err := publishPrivate(path, true, func(w io.Writer) error {
		_, err := io.WriteString(w, issued.Token+"\n")
		return err
	}); err != nil {
		return mcpBinding{}, mcpAgent{}, err
	}
	return b, a, nil
}

func writeDirectoryResult(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	if !gf.json {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

func listAgentBoards(cmd *cobra.Command) error {
	b, _, err := verifiedAgentBinding(cmd.Context(), "")
	if err != nil {
		return err
	}
	legacy := func() error {
		if err := printClientPages(cmd, b.client, yak.Request{Method: http.MethodGet, Path: "/v1/boards"}, "boards"); err != nil {
			return inviteHTTPError("list invited boards", err)
		}
		return nil
	}
	if !b.hasLocalEndpoint() {
		return legacy()
	}
	var directory struct {
		Boards []directoryBoard `json:"boards"`
	}
	if _, err := b.client.Do(cmd.Context(), yak.Request{Method: http.MethodGet, Path: projectDirectory}, &directory); err != nil {
		var p *yak.Problem
		if errors.As(err, &p) && (p.Status == http.StatusForbidden || p.Status == http.StatusNotFound || p.Status == http.StatusMethodNotAllowed) {
			return legacy()
		}
		return inviteHTTPError("list project boards", err)
	}
	if !slices.ContainsFunc(directory.Boards, func(board directoryBoard) bool { return board.ID == b.board }) {
		var home directoryBoard
		if _, err := b.client.Do(cmd.Context(), yak.Request{Method: http.MethodGet, Path: yak.BoardPath(b.board, "")}, &home); err != nil {
			return inviteHTTPError("read invited board", err)
		}
		if home.ID != b.board {
			return errors.New("the server did not return the invited board")
		}
		home.Joined = true
		directory.Boards = append([]directoryBoard{home}, directory.Boards...)
	}
	return writeDirectoryResult(cmd, directory)
}

func localDirectoryAgent(ctx context.Context) (mcpBinding, error) {
	if gf.agent == "" {
		return mcpBinding{}, usage("select a saved local agent with --agent HANDLE")
	}
	b, _, err := verifiedAgentBinding(ctx, "")
	if err != nil {
		return mcpBinding{}, err
	}
	if !b.hasLocalEndpoint() {
		return mcpBinding{}, usage("this command requires a saved agent from a local Yak workspace")
	}
	return b, nil
}

func createAgentBoard(cmd *cobra.Command, name string) error {
	b, err := localDirectoryAgent(cmd.Context())
	if err != nil {
		return err
	}
	var result directoryBoard
	r := yak.Request{Method: http.MethodPost, Path: projectDirectory, IdempotencyKey: idemKey(cmd), Body: map[string]string{"name": name}}
	if _, err := b.client.Do(cmd.Context(), r, &result); err != nil {
		return inviteHTTPError("create project board", err)
	}
	return writeDirectoryResult(cmd, result)
}

func joinAgentBoard(cmd *cobra.Command, args []string) error {
	board := args[0]
	if !mcpPathID(board) {
		return usage("supply one project board ID")
	}
	b, err := localDirectoryAgent(cmd.Context())
	if err != nil {
		return err
	}
	var result directoryBoard
	err = withAgentBoardCache(b.handle, board, func(path string) error {
		// Invalidate before the request. Even a lost response or interrupted
		// process must not leave a read-only pre-join token cached.
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		r := yak.Request{Method: http.MethodPost, Path: projectDirectory + "/" + url.PathEscape(board) + "/join"}
		if _, err := b.client.Do(cmd.Context(), r, &result); err != nil {
			return inviteHTTPError("join project board", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeDirectoryResult(cmd, result)
}
