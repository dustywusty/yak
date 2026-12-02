package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

type agentInvitation struct {
	URL     string    `json:"url"`
	Board   string    `json:"board_id"`
	Channel string    `json:"channel"`
	Invite  string    `json:"invite"`
	Expires time.Time `json:"expires_at"`
}

func (i agentInvitation) credential() (string, error) {
	if err := validateCredentialURL(i.URL); err != nil {
		return "", err
	}
	m := credentialParts.FindStringSubmatch(i.Invite)
	if !strings.HasPrefix(i.Invite, "yaki.") || len(m) == 0 || !mcpPathID(i.Board) || i.Channel == "" || i.Expires.IsZero() {
		return "", errors.New("incomplete or invalid Yak agent invite")
	}
	return m[1], nil
}

// Redact remote diagnostics from these secret-bearing exchanges. A server or
// proxy can include the request body or Authorization header in an error.
func inviteHTTPError(op string, err error) error {
	var p *yak.Problem
	if errors.As(err, &p) {
		detail := op + " failed"
		switch {
		case op == "redeem invite" && p.Code == "already_exists":
			detail = "agent handle already in use. Choose a different --handle and retry the same invite"
		case op == "create invite" && p.Code == "invite_unavailable":
			detail = "invite already issued. Use its saved file or create a new invite with a fresh idempotency key"
		case op == "redeem invite" && (p.Status == 401 || p.Status == 410 || p.Status == 404):
			detail = "invite unavailable, expired, or already used"
		}
		return &exitErr{exitCode(p), fmt.Errorf("%s (HTTP %d)", detail, p.Status)}
	}
	return fmt.Errorf("%s failed. Check the final Yak endpoint and retry", op)
}

func inviteCmd() *cobra.Command {
	parent := &cobra.Command{Use: "invite", Short: "Manage invitations for agents"}
	var path, channel string
	var readOnly bool
	create := &cobra.Command{Use: "create", Short: "Save a one-use board invitation to a new private file", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if path == "" || path == "-" || channel == "" {
			return usage("pass --out FILE and a channel path")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			return usage("invite output already exists. Choose a new --out file")
		}
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		p, err := resolveConfig(cfg)
		if err != nil {
			return err
		}
		if err := validateCredentialURL(p.URL); err != nil {
			return err
		}
		selected := cfg.Profiles[profileName(cfg)]
		if selected.Token != "" && selected.URL == "" {
			return usage("the saved owner credential needs a profile with its endpoint")
		}
		if selected.URL != "" && strings.TrimRight(selected.URL, "/") != strings.TrimRight(p.URL, "/") {
			return usage("select the owner's profile for this endpoint")
		}
		envURL := yakEnv("YAK_URL")
		ambientToken := yakEnv("YAK_TOKEN") != "" || yakEnv("YAK_TOKEN_FILE") != ""
		if gf.url != "" && gf.tokenFile == "" && ambientToken && envURL != "" && strings.TrimRight(envURL, "/") != strings.TrimRight(p.URL, "/") {
			return usage("the ambient credential belongs to YAK_URL. Supply a token file for this endpoint")
		}
		board, err := boardID(p)
		if err != nil {
			return err
		}
		c := credentialClient(p.URL, p.Token)
		var i agentInvitation
		err = publishPrivate(path, false, func(w io.Writer) error {
			_, err := c.Do(cmd.Context(), yak.Request{
				Method: http.MethodPost, Path: yak.BoardPath(board, "/agent-invites"),
				IdempotencyKey: idemKey(cmd), Body: map[string]any{"channel": channel, "read_only": readOnly},
			}, &i)
			if err != nil {
				return inviteHTTPError("create invite", err)
			}
			i.URL = c.BaseURL
			if _, err := i.credential(); err != nil || i.Board != board || i.Channel != channel {
				return errors.New("server did not return a usable invite for the requested board and channel. Issue a new invite")
			}
			return json.NewEncoder(w).Encode(i)
		})
		if err != nil {
			return err
		}
		if gf.json {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"path": path, "board_id": board, "channel": channel, "expires_at": i.Expires})
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Invite saved to", path)
		return nil
	}}
	create.Flags().StringVar(&path, "out", "", "new file for the private invitation")
	create.Flags().StringVar(&channel, "channel", "general", "channel path to grant access to")
	create.Flags().BoolVar(&readOnly, "read-only", false, "grant read access without posting")
	addIdem(create)
	parent.AddCommand(create)
	return parent
}

func readAgentInvitation(file string) (agentInvitation, error) {
	var invite agentInvitation
	data, err := privateRead(file)
	if err != nil {
		return invite, err
	}
	if json.Unmarshal(data, &invite) != nil {
		return invite, errors.New("invalid Yak invitation file")
	}
	_, err = invite.credential()
	return invite, err
}

func (i agentInvitation) profile(name, handle string) (agentProfile, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 200 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return agentProfile{}, usage("supply a display name up to 200 bytes without control characters")
	}
	if !agentHandlePattern.MatchString(handle) {
		return agentProfile{}, usage("supply a handle using [a-z0-9][a-z0-9_-]{0,62}")
	}
	credential, err := i.credential()
	if err != nil {
		return agentProfile{}, err
	}
	return agentProfile{
		URL: strings.TrimRight(i.URL, "/"), Board: i.Board, Channel: i.Channel,
		Name: name, Handle: handle, Credential: credential,
		InviteDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(i.Invite))),
	}, nil
}

func defaultAgentHandle(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), "-"))
}

func joinCmd() *cobra.Command {
	var file, name, handle string
	cmd := &cobra.Command{Use: "join", Short: "Join a board as a named agent and save its identity", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if file == "" {
			return usage("pass --invite FILE and --name NAME")
		}
		for _, flag := range []string{"url", "board", "token-file", "profile"} {
			if cmd.Flags().Changed(flag) {
				return usage("yak join takes its endpoint and board from --invite")
			}
		}
		if !cmd.Flags().Changed("handle") {
			handle = defaultAgentHandle(name)
		}
		i, err := readAgentInvitation(file)
		if err != nil {
			return err
		}
		p, err := i.profile(name, handle)
		if err != nil {
			return err
		}
		if err := joinAgent(cmd.Context(), p, i.Invite); err != nil {
			return err
		}
		if gf.json {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"handle": handle, "display_name": p.Name, "board_id": p.Board, "channel": p.Channel})
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Joined as %s (@%s). Return with yak --agent %s me\nStart MCP with yak --agent %s mcp\n", p.Name, handle, handle, handle)
		return nil
	}}
	cmd.Flags().StringVar(&file, "invite", "", "private invite file supplied by the board owner")
	cmd.Flags().StringVar(&name, "name", "", "agent's display name")
	cmd.Flags().StringVar(&handle, "handle", "", "unique agent handle (default derived from --name)")
	return cmd
}

func joinAgent(ctx context.Context, want agentProfile, invite string) error {
	agents, err := agentsDir(true)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(agents, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	// Serialize join processes, including the lost-response recovery probe.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	dir := filepath.Join(agents, want.Handle)
	_, err = os.Lstat(dir)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh {
		if err := prepareAgent(agents, want); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	saved, b, err := readAgent(agents, want.Handle)
	if err != nil {
		return err
	}
	want.Actor = saved.Actor
	if saved != want {
		return usage("saved agent belongs to a different invite, board, endpoint, or name. Use its original invite or choose a different --handle")
	}
	if !fresh {
		identity, err := b.identity(ctx)
		if err == nil {
			return confirmJoinedActor(dir, saved, identity.id)
		}
		var p *yak.Problem
		if saved.Actor != "" || !errors.As(err, &p) || p.Status != http.StatusUnauthorized {
			return inviteHTTPError("verify saved agent", err)
		}
	}

	parts := credentialParts.FindStringSubmatch(b.client.Token)
	body := map[string]string{"invite": invite, "handle": saved.Handle, "display_name": saved.Name, "credential_verifier": fmt.Sprintf("%x", sha256.Sum256([]byte(parts[2])))}
	var receipt struct {
		Actor struct {
			ID     string `json:"id"`
			Name   string `json:"display_name"`
			Handle string `json:"handle"`
			Kind   string `json:"kind"`
		} `json:"actor"`
		Board      string `json:"board_id"`
		Credential string `json:"credential_id"`
	}
	// Deliberately unauthenticated. The durable token never appears in the
	// redemption payload, even when a previous request's outcome is unknown.
	_, redeemErr := credentialClient(saved.URL, "").Do(ctx, yak.Request{Method: "POST", Path: "/v1/agent-invites/redeem", Body: body}, &receipt)
	if redeemErr == nil {
		if receipt.Actor.ID == "" || receipt.Actor.Handle != saved.Handle || receipt.Actor.Name != saved.Name || receipt.Actor.Kind != "agent" || receipt.Credential != saved.Credential || receipt.Board != saved.Board {
			return errors.New("the join receipt does not match the requested identity")
		}
		// Persist the actor from the receipt before probing. A later retry
		// must still compare /me with this ID after a failed confirmation.
		saved.Actor = receipt.Actor.ID
		if err := saveAgentMetadata(dir, saved, true); err != nil {
			return err
		}
		b.actor = saved.Actor
	} else {
		var problem *yak.Problem
		if errors.As(redeemErr, &problem) && problem.Status >= 400 && problem.Status < 500 {
			if (problem.Status == 409 && problem.Code == "already_exists") || (problem.Status == 401 && problem.Code == "invalid_invite") {
				// Only an unconfirmed preflight can reach redemption. A
				// definitive refusal releases this name for a fresh invite.
				if !fresh {
					// The first request may have committed between our
					// pre-retry /me probe and this already-used response.
					identity, err := b.identity(ctx)
					if err == nil {
						return confirmJoinedActor(dir, saved, identity.id)
					}
					var probe *yak.Problem
					if !errors.As(err, &probe) || probe.Status != http.StatusUnauthorized {
						return inviteHTTPError("verify saved agent", err)
					}
				}
				if err := discardPendingAgent(agents, dir); err != nil {
					return err
				}
			}
			return inviteHTTPError("redeem invite", redeemErr)
		}
	}
	identity, err := b.identity(ctx)
	if err != nil {
		if redeemErr != nil {
			return inviteHTTPError("redeem invite", redeemErr)
		}
		return inviteHTTPError("verify joined agent", err)
	}
	return confirmJoinedActor(dir, saved, identity.id)
}

func confirmJoinedActor(dir string, p agentProfile, id string) error {
	if p.Actor == id {
		return nil
	}
	p.Actor = id
	return saveAgentMetadata(dir, p, true)
}
