package main

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dustywusty/yak/internal/ids"
)

var localNoncePattern = regexp.MustCompile(`^[a-z2-7]{52}$`)

type sidebarSessionInfo struct {
	Endpoint  string    `json:"endpoint"`
	BoardID   string    `json:"board_id"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type sidebarContextKey struct{}

// Each connection owns one short-lived challenge. A proof for this socket
// cannot authorize issuance on a new connection, even before it is consumed.
type sidebarChallenge struct {
	mu      sync.Mutex
	nonce   string
	expires time.Time
}

func withSidebarChallenge(ctx context.Context, _ net.Conn) context.Context {
	return context.WithValue(ctx, sidebarContextKey{}, &sidebarChallenge{})
}

func (c *sidebarChallenge) begin() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nonce = ids.Secret()
	c.expires = time.Now().Add(15 * time.Second)
	return c.nonce
}

func sidebarProof(secret, nonce string) string {
	// /local/probe signs only base32 challenges. It cannot sign this message.
	return localSignature(secret, "yak/local/sidebar-session/v1/"+nonce)
}

func (c *sidebarChallenge) consume(secret, proof string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nonce == "" || !time.Now().Before(c.expires) || !hmac.Equal([]byte(proof), []byte(sidebarProof(secret, c.nonce))) {
		return false
	}
	c.nonce = ""
	return true
}

func (s *localServer) issueSidebarSession(w http.ResponseWriter, r *http.Request) {
	challenge, _ := r.Context().Value(sidebarContextKey{}).(*sidebarChallenge)
	if challenge == nil || !challenge.consume(s.secret, r.Header.Get("Yak-Sidebar-Proof")) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	issued, err := s.svc.LocalSidebarCredential(r.Context(), s.workspace)
	if err != nil {
		s.log.Error("issue local sidebar credential", "err", err)
		http.Error(w, "could not start sidebar session", http.StatusInternalServerError)
		return
	}
	localJSON(w, sidebarSessionInfo{
		Endpoint: strings.TrimSuffix("http://"+r.Host, ":80"), BoardID: s.workspace.BoardID,
		Token: issued.Token, ExpiresAt: issued.Credential.ExpiresAt,
	})
}

func printSidebarSession(ctx context.Context, out io.Writer, dir, expected string) error {
	c, err := readLocal(dir)
	if err != nil {
		return fmt.Errorf("read running local Yak connection: %w", err)
	}
	c, matches := c.forOrigin(expected)
	if c.Board == "" || !matches {
		return errors.New("the configured origin does not match this local Yak board")
	}
	origin := strings.TrimSuffix(c.URL, ":80")

	// The second request must travel on the socket whose peer answered the
	// probe. If it closes, fail before sending anything to a replacement.
	var dialed atomic.Bool
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !dialed.CompareAndSwap(false, true) {
			return nil, errors.New("local Yak closed its verified connection")
		}
		return dialLocal(ctx, network, addr)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: localHTTP.Timeout, CheckRedirect: localHTTP.CheckRedirect}
	challenge, err := c.probe(ctx, client, true)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/local/sidebar-session", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Yak-Sidebar-Proof", sidebarProof(c.LaunchSecret, challenge))
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var info sidebarSessionInfo
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&info) != nil ||
		info.Endpoint != origin || info.BoardID != c.Board || !info.ExpiresAt.After(time.Now()) ||
		info.Token == "" || info.Token == c.Token || info.Token == c.LaunchSecret {
		return errors.New("local Yak could not issue a sidebar session")
	}
	return json.NewEncoder(out).Encode(info)
}
