package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

// Profile is one saved endpoint + credential. Tokens are stored in the
// config file with 0600 permissions; YAK_TOKEN overrides it.
type Profile struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
	Board string `json:"board,omitempty"`
}

type Config struct {
	Current  string             `json:"current"`
	Profiles map[string]Profile `json:"profiles"`
}

var gf struct {
	agent     string
	profile   string
	url       string
	board     string
	tokenFile string
	json      bool
	runID     string
}

func addGlobalFlags(root *cobra.Command) {
	pf := root.PersistentFlags()
	pf.StringVar(&gf.agent, "agent", "", "use a saved agent identity from yak join (env YAK_AGENT for client commands)")
	root.PersistentPreRunE = selectAgent
	pf.StringVar(&gf.profile, "profile", "", "config profile (env YAK_PROFILE)")
	pf.StringVar(&gf.url, "url", "", "server base URL (env YAK_URL)")
	pf.StringVar(&gf.board, "board", "", "board ID (env YAK_BOARD)")
	pf.StringVar(&gf.tokenFile, "token-file", "", "read the bearer token from this file (env YAK_TOKEN_FILE; YAK_TOKEN holds a token)")
	pf.BoolVar(&gf.json, "json", false, "print JSON (NDJSON for streams)")
	pf.StringVar(&gf.runID, "run-id", "", "attach Yak-Run-Id to requests (env YAK_RUN_ID); attribution only")
}

// The launcher exports YAK_AGENT for child CLI commands. MCP requires an
// explicit launch binding; join gets its binding exclusively from the invite.
func selectAgent(cmd *cobra.Command, _ []string) error {
	root := cmd.Root()
	top := cmd
	for top.Parent() != nil && top.Parent() != root {
		top = top.Parent()
	}
	launcherAgent := os.Getenv("YAK_AGENT")
	if cmd.Flags().Changed("agent") {
		if launcherAgent != "" && gf.agent != launcherAgent {
			return usage("--agent conflicts with YAK_AGENT")
		}
	} else {
		if top.Name() == "join" || top.Name() == "mcp" {
			return nil
		}
		gf.agent = launcherAgent
		if gf.agent == "" {
			return nil
		}
	}
	if !agentHandlePattern.MatchString(gf.agent) {
		return usage("--agent or YAK_AGENT requires a saved agent handle")
	}
	if cmd.Flags().Changed("url") || cmd.Flags().Changed("profile") || cmd.Flags().Changed("token-file") {
		return usage("the saved agent already selects the endpoint and credential")
	}
	if cmd.Flags().Changed("board") && !mcpPathID(gf.board) {
		return usage("--board requires a board ID")
	}
	switch top.Name() {
	case "up", "serve", "admin", "migrate", "login", "join", "invite":
		return usage("%s does not use a saved agent", top.Name())
	case "board":
		if cmd.Name() == "use" {
			return usage("select a local project for this command with --board ID")
		}
	}
	return nil
}

func configPath() string {
	if p := yakEnv("YAK_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		dir = xdg
	} else if home, err := os.UserHomeDir(); err == nil {
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "yak", "config.json")
}

func loadConfig() (*Config, error) {
	c := &Config{Profiles: map[string]Profile{}}
	path := configPath()
	b, err := os.ReadFile(path)
	// Keep existing logins readable; future saves use the new directory.
	if errors.Is(err, os.ErrNotExist) && yakEnv("YAK_CONFIG") == "" {
		oldPath := filepath.Join(filepath.Dir(filepath.Dir(path)), "abby", "config.json")
		b, err = os.ReadFile(oldPath)
	}
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", configPath(), err)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]Profile{}
	}
	return c, nil
}

func saveConfig(c *Config) error {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, b, 0o600)
}

func profileName(c *Config) string {
	if gf.profile != "" {
		return gf.profile
	}
	if p := yakEnv("YAK_PROFILE"); p != "" {
		return p
	}
	if c.Current != "" {
		return c.Current
	}
	return "default"
}

// resolved returns the effective profile after flags and environment.
func resolved() (Profile, error) {
	c, err := loadConfig()
	if err != nil {
		return Profile{}, err
	}
	return resolveConfig(c)
}

func resolveConfig(c *Config) (Profile, error) {
	name := profileName(c)
	p := c.Profiles[name]
	endpoint := gf.url
	if endpoint == "" {
		endpoint = yakEnv("YAK_URL")
	}
	explicit := gf.profile != "" || yakEnv("YAK_PROFILE") != "" || c.Current != ""
	useLocal := p.URL == "" && p.Token == "" && (name == "local" || (!explicit && endpoint == "" &&
		gf.tokenFile == "" && yakEnv("YAK_TOKEN") == "" && yakEnv("YAK_TOKEN_FILE") == ""))
	if useLocal {
		dir, err := localDir()
		if err != nil {
			return Profile{}, err
		}
		local, err := readLocal(dir)
		switch {
		case errors.Is(err, os.ErrNotExist) && name != "local":
			// No local board has been started. Keep the normal client defaults.
		case err != nil:
			return Profile{}, fmt.Errorf("open the local profile with yak up: %w", err)
		default:
			if endpoint != "" {
				var matches bool
				local, matches = local.forOrigin(endpoint)
				if !matches {
					return Profile{}, usage("the local profile belongs to %s; use a separate profile for another server", local.URL)
				}
			}
			if err = local.verify(context.Background()); err != nil {
				return Profile{}, fmt.Errorf("start your local board with yak up: %w", err)
			}
			chosenBoard := p.Board
			p = local.Profile
			if chosenBoard != "" {
				p.Board = chosenBoard
			}
		}
	}
	if endpoint != "" {
		p.URL = endpoint
	}
	if v := yakEnv("YAK_TOKEN"); v != "" {
		p.Token = v
	}
	// Select the credential environment as a family: a new token must not
	// be overridden by a stale legacy token-file setting.
	tf := yakEnv("YAK_TOKEN_FILE")
	if os.Getenv("YAK_TOKEN") != "" && os.Getenv("YAK_TOKEN_FILE") == "" {
		tf = ""
	}
	if gf.tokenFile != "" {
		tf = gf.tokenFile
	}
	if tf != "" {
		b, err := os.ReadFile(tf)
		if err != nil {
			return p, err
		}
		p.Token = strings.TrimSpace(string(b))
	}
	if v := yakEnv("YAK_BOARD"); v != "" {
		p.Board = v
	}
	if gf.board != "" {
		p.Board = gf.board
	}
	if p.URL == "" {
		p.URL = "http://localhost:8080"
	}
	return p, nil
}

func client(ctx context.Context) (*yak.Client, Profile, error) {
	if gf.agent != "" {
		binding, _, err := verifiedAgentBinding(ctx, gf.board)
		if err != nil {
			return nil, Profile{}, err
		}
		binding.client.RunID = gf.runID
		return binding.client, Profile{URL: binding.client.BaseURL, Board: binding.board, Token: binding.client.Token}, nil
	}
	p, err := resolved()
	if err != nil {
		return nil, p, err
	}
	c := yak.New(p.URL, p.Token)
	if isBoardAlias(p.URL) {
		c.HTTP.Transport = localTransport
		c.HTTP.CheckRedirect = rejectCredentialRedirect
	}
	c.UserAgent = "yak-cli/" + version
	c.RunID = gf.runID
	if c.RunID == "" {
		c.RunID = yakEnv("YAK_RUN_ID")
	}
	return c, p, nil
}

func boardID(p Profile) (string, error) {
	if p.Board == "" {
		return "", usage("no board selected; pass --board, set YAK_BOARD, or run `yak board use <id>`")
	}
	return p.Board, nil
}

func readSecret(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, 4096))
	return strings.TrimSpace(string(b)), err
}
