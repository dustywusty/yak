package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/sdk/go/yak"
)

var agentHandlePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
var credentialParts = regexp.MustCompile(`^(?:yaki|yak)\.(cred_[a-z2-7]{26})\.([a-z2-7]{52})$`)

func validateCredentialURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "\\?#") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == boardHost || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return usage("use an HTTPS Yak URL or a local HTTP address such as http://yak.localhost")
	}
	return nil
}

func credentialClient(endpoint, token string) *yak.Client {
	c := yak.New(endpoint, token)
	if isBoardAlias(endpoint) {
		c.HTTP.Transport = localTransport
	}
	c.UserAgent = "yak-cli/" + version
	c.HTTP.CheckRedirect = rejectCredentialRedirect
	return c
}

func rejectCredentialRedirect(*http.Request, []*http.Request) error {
	return errors.New("use the final Yak URL directly")
}

type agentProfile struct {
	URL          string `json:"url"`
	Board        string `json:"board_id"`
	Channel      string `json:"channel"`
	Handle       string `json:"handle"`
	Name         string `json:"display_name"`
	Credential   string `json:"credential_id"`
	InviteDigest string `json:"invite_digest"`
	Actor        string `json:"actor_id,omitempty"` // from the redemption receipt or GET /v1/me recovery
}

// The agent namespace is independent of the login config, including YAK_CONFIG
// and the current owner profile. Never fall back to a working-directory path.
func agentsDir(create bool) (string, error) {
	return privateConfigDir("agents", create)
}

func privateConfigDir(name string, create bool) (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	if !filepath.IsAbs(base) {
		return "", usage("the user configuration directory must be absolute")
	}
	dir := filepath.Join(base, "yak", name)
	return protectedDir(create, base, filepath.Dir(dir), dir)
}

// Parent directories may be readable. The final directory is user-only.
func protectedDir(create bool, paths ...string) (string, error) {
	dir := paths[len(paths)-1]
	for _, path := range paths {
		info, err := os.Lstat(path)
		if create && errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(path, 0700); err != nil {
				return "", err
			}
			if err := syncDirectory(filepath.Dir(path)); err != nil {
				return "", err
			}
			info, err = os.Lstat(path)
		}
		if err != nil {
			return "", err
		}
		perm := os.FileMode(0022)
		if path == dir {
			perm = 0077
		}
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Mode().Perm()&perm != 0 {
			return "", fmt.Errorf("expected an owned, protected directory at %s", path)
		}
	}
	return dir, nil
}

func privateRead(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const limit = 32 * 1024
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Size() > limit {
		return nil, fmt.Errorf("%s must be an owned, private regular file (chmod 600)", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(data) > limit {
		return nil, errors.New("private file exceeds size limit")
	}
	return data, err
}

func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Publish only complete, synced private files. Linking an invitation to its
// final name fails atomically if any file (including a symlink) already exists.
func publishPrivate(path string, replace bool, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".yak-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = write(f); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if replace {
		err = os.Rename(f.Name(), path)
	} else {
		err = os.Link(f.Name(), path)
	}
	if err != nil {
		return err
	}
	return syncDirectory(dir)
}

func saveAgentMetadata(dir string, p agentProfile, replace bool) error {
	return publishPrivate(filepath.Join(dir, "identity.json"), replace, func(w io.Writer) error {
		return json.NewEncoder(w).Encode(p)
	})
}

// Stage both files in the private parent and publish them together before any
// network request can consume the invite. A stopped process leaves either an
// intact named identity or an unused staging directory.
func prepareAgent(agents string, p agentProfile) error {
	stage, err := os.MkdirTemp(agents, ".join-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	token := "yak." + p.Credential + "." + ids.Secret() + "\n"
	if err := publishPrivate(filepath.Join(stage, "token"), false, func(w io.Writer) error {
		_, err := io.WriteString(w, token)
		return err
	}); err != nil {
		return err
	}
	if err := saveAgentMetadata(stage, p, false); err != nil {
		return err
	}
	if err := os.Rename(stage, filepath.Join(agents, p.Handle)); err != nil {
		return err
	}
	return syncDirectory(agents)
}

func readAgent(agents, handle string) (agentProfile, mcpBinding, error) {
	var p agentProfile
	var binding mcpBinding
	if !agentHandlePattern.MatchString(handle) {
		return p, binding, usage("invalid saved agent handle")
	}
	dir := filepath.Join(agents, handle)
	info, err := os.Lstat(dir)
	if err != nil {
		return p, binding, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return p, binding, errors.New("the named agent directory must be private and owned by you")
	}
	data, err := privateRead(filepath.Join(dir, "identity.json"))
	if err != nil {
		return p, binding, err
	}
	if json.Unmarshal(data, &p) != nil || p.Handle != handle || p.Name == "" || p.Credential == "" || p.Board == "" || p.Channel == "" || p.InviteDigest == "" {
		return p, binding, errors.New("invalid saved agent identity")
	}
	if err := validateCredentialURL(p.URL); err != nil {
		return p, binding, err
	}
	raw, err := privateRead(filepath.Join(dir, "token"))
	if err != nil {
		return p, binding, err
	}
	token := strings.TrimSpace(string(raw))
	parts := credentialParts.FindStringSubmatch(token)
	if len(parts) == 0 || !strings.HasPrefix(token, "yak.") || parts[1] != p.Credential {
		return p, binding, errors.New("the token does not match the saved agent identity")
	}
	binding = mcpBinding{
		client: credentialClient(p.URL, token), board: p.Board, actor: p.Actor,
		handle: handle, displayName: p.Name, credential: p.Credential, channel: p.Channel,
	}
	return p, binding, nil
}

func savedAgentBinding() (mcpBinding, error) {
	agents, err := agentsDir(false)
	if err != nil {
		return mcpBinding{}, err
	}
	p, b, err := readAgent(agents, gf.agent)
	if err != nil {
		return mcpBinding{}, err
	}
	if p.Actor == "" {
		return mcpBinding{}, errors.New("finish yak join with the original invite and name first")
	}
	return b, nil
}

// Release the handle in one rename. A process interruption during cleanup
// cannot leave half a profile at the user's chosen name.
func discardPendingAgent(agents, dir string) error {
	trash, err := os.MkdirTemp(agents, ".rejected-")
	if err != nil {
		return err
	}
	defer os.Remove(trash)
	rejected := filepath.Join(trash, "identity")
	if err := os.Rename(dir, rejected); err != nil {
		return err
	}
	defer os.Remove(rejected)
	// A user may have placed unrelated files beside the managed files.
	for _, name := range []string{"token", "identity.json"} {
		if err := os.Remove(filepath.Join(rejected, name)); err != nil {
			return err
		}
	}
	return syncDirectory(agents)
}
