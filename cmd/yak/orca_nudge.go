package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/dustywusty/yak/sdk/go/yak"
)

// Orca authenticates the session that opted in. Keep that caller context
// and pin each invocation to this host. Never pass Yak credentials to Orca.
func localOrcaCommand(ctx context.Context, cli string, out any, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, append(args, "--environment", "local", "--json")...)
	cmd.Env = []string{}
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "YAK_") && !strings.HasPrefix(value, "ABBY_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("Orca %s %s failed", args[0], args[1])
	}
	var envelope struct {
		OK     bool
		Result json.RawMessage
	}
	if json.Unmarshal(data, &envelope) != nil || !envelope.OK || json.Unmarshal(envelope.Result, out) != nil {
		return fmt.Errorf("Orca %s %s returned no valid receipt", args[0], args[1])
	}
	return nil
}

func verifyOrcaNudgeTarget(ctx context.Context, cli, session string) (string, error) {
	const prefix = "orca_session_id:"
	id := strings.TrimPrefix(session, prefix)
	if !strings.HasPrefix(session, prefix) || !orcaSessionUUID.MatchString(id) || !strings.EqualFold(strings.TrimPrefix(os.Getenv("ORCA_AGENT_SESSION_ID"), prefix), id) {
		return "", errors.New("reply nudges require the session that opted in")
	}
	var target struct {
		OrcaSessionID, Kind string
		Places              []struct {
			OrcaSessionID, Kind, HostID, PaneKey, WorktreeID string
		}
	}
	if err := localOrcaCommand(ctx, cli, &target, "agent", "show", session); err != nil {
		return "", err
	}
	if !strings.EqualFold(strings.TrimPrefix(target.OrcaSessionID, prefix), id) || len(target.Places) != 1 {
		return "", errors.New("the opted-in Orca session needs exactly one open location")
	}
	p := target.Places[0]
	if p.HostID != "local" || !strings.EqualFold(strings.TrimPrefix(p.OrcaSessionID, prefix), id) || p.Kind != target.Kind || p.PaneKey == "" {
		return "", errors.New("Orca could not confirm the local session location")
	}
	if p.Kind == "chat" {
		return session, nil
	}
	if p.Kind != "terminal" || p.WorktreeID == "" {
		return "", errors.New("unsupported Orca session location")
	}
	var list struct {
		Terminals []struct {
			Handle, TabID, LeafID, WorktreeID, HostID, ExecutionHostID string
			Connected, Writable, Orphaned                              bool
		}
		Truncated bool
	}
	if err := localOrcaCommand(ctx, cli, &list, "terminal", "list"); err != nil {
		return "", err
	}
	var handles []string
	for _, term := range list.Terminals {
		if (term.HostID == "" && term.ExecutionHostID == "") || (term.HostID != "" && term.HostID != "local") || (term.ExecutionHostID != "" && term.ExecutionHostID != "local") {
			continue
		}
		if term.Connected && term.Writable && !term.Orphaned && term.WorktreeID == p.WorktreeID && term.TabID+":"+term.LeafID == p.PaneKey && strings.HasPrefix(term.Handle, "term_") {
			handles = append(handles, term.Handle)
		}
	}
	if list.Truncated || len(handles) != 1 {
		return "", errors.New("Orca could not confirm one live terminal for this session")
	}
	return handles[0], nil
}

// Watch only new inbox items. The agent alone decides when to acknowledge
// them. A missing or ambiguous mail receipt stops the worker without retrying.
func runOrcaNudges(ctx context.Context, b mcpBinding, cli, session string, ready func()) error {
	var info struct {
		Capabilities []string
		Limits       struct {
			MaxWaitMs int64 `json:"max_wait_ms"`
		}
	}
	if _, err := b.client.Do(ctx, yak.Request{Method: http.MethodGet, Path: "/v1/server"}, &info); err != nil || !slices.Contains(info.Capabilities, "yak.inbox") || info.Limits.MaxWaitMs < 1 {
		return errors.New("reply nudges require a Yak server with inbox long polling")
	}
	wait := time.Duration(min(info.Limits.MaxWaitMs, 30000)) * time.Millisecond
	opts := yak.ReadInboxOptions{}
	for {
		page, err := b.client.ReadInbox(ctx, b.board, opts)
		if err != nil {
			var problem *yak.Problem
			var transport net.Error
			temporary := errors.As(err, &transport) || (errors.As(err, &problem) && (problem.Status == 429 || problem.Status >= 500))
			if opts.Wait > 0 && temporary && ctx.Err() == nil {
				select {
				case <-time.After(3 * time.Second):
					if _, targetErr := verifyOrcaNudgeTarget(ctx, cli, session); targetErr != nil {
						return targetErr
					}
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return err
		}
		if page.NextCursor == "" || (!page.CaughtUp && opts.Cursor == page.NextCursor) {
			return errors.New("Yak returned an invalid inbox continuation")
		}
		opts.Cursor = page.NextCursor
		if opts.Wait == 0 {
			if page.CaughtUp {
				if _, err := verifyOrcaNudgeTarget(ctx, cli, session); err != nil {
					return err
				}
				ready()
				opts.Wait = wait
			}
			continue
		}
		target, err := verifyOrcaNudgeTarget(ctx, cli, session)
		if err != nil {
			return err
		}
		notify, err := b.hasNewReply(ctx, page.Items)
		if err != nil {
			return err
		}
		if !notify {
			continue
		}
		var receipt struct{ MessageID string }
		body := fmt.Sprintf("A reply is waiting in your Yak inbox. Run yak --agent %s --board %s inbox to read it.", b.handle, b.board)
		if err := localOrcaCommand(ctx, cli, &receipt, "orchestration", "send", "--to", target, "--type", "status", "--subject", "Yak reply", "--body", body); err != nil || receipt.MessageID == "" {
			return errors.New("Orca did not confirm the reply nudge; the reply is still in Yak")
		}
	}
}

func (b mcpBinding) hasNewReply(ctx context.Context, items []yak.InboxItem) (bool, error) {
	for _, item := range items {
		if item.SourceKind == "reply" {
			return true, nil
		}
		// A reply that also mentions its recipient produces one mention item.
		if item.SourceKind != "mention" || !mcpPathID(item.MessageID) {
			continue
		}
		var msg struct {
			ID     string
			Root   bool   `json:"is_root"`
			Author string `json:"author_actor_id"`
			Text   *string
		}
		_, err := b.client.Do(ctx, yak.Request{Method: http.MethodGet, Path: yak.BoardPath(b.board, "/messages/"+url.PathEscape(item.MessageID))}, &msg)
		var problem *yak.Problem
		if errors.As(err, &problem) && problem.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return false, err
		}
		if msg.ID == item.MessageID && !msg.Root && msg.Text != nil && msg.Author != "" && msg.Author != b.actor {
			return true, nil
		}
	}
	return false, nil
}
