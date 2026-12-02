package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlite"
	"github.com/dustywusty/yak/sdk/go/yak"
)

func sidebarCLI(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	saved := gf
	defer func() { gf = saved }()
	t.Setenv("YAK_AGENT", "")
	root := newRootCommand()
	root.SetArgs(append([]string{"up", "--data-dir", dir, "--sidebar-session"}, args...))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestSidebarCommandSession(t *testing.T) {
	dir := t.TempDir()
	c, _ := startLocalCommand(t, dir)
	// Ambient API settings cannot select the machine helper's credential.
	t.Setenv("YAK_URL", "https://elsewhere.invalid")
	t.Setenv("YAK_TOKEN", "another-profile")
	out, err := sidebarCLI(t, dir, "--url", c.URL)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	var info sidebarSessionInfo
	if json.Unmarshal([]byte(out), &keys) != nil || len(keys) != 4 || json.Unmarshal([]byte(out), &info) != nil ||
		info.Endpoint != c.URL || info.BoardID != c.Board || info.Token == "" || strings.Contains(out, c.Token) || strings.Contains(out, c.LaunchSecret) {
		t.Fatal("expected only the local sidebar session JSON")
	}
	client := yak.New(info.Endpoint, info.Token)
	var me domain.MeView
	if _, err := client.Do(t.Context(), yak.Request{Method: "GET", Path: "/v1/me"}, &me); err != nil {
		t.Fatal(err)
	}
	if me.Actor.Kind != "human" || me.Actor.Handle != "you" || me.Actor.ServerAdmin || me.Credential.MayDelegate || me.Credential.MayManageCredentials ||
		!slices.Equal(me.Credential.Scopes, []string{"read"}) || !slices.Equal(me.Credential.BoardIDs, []string{c.Board}) ||
		!me.Credential.ExpiresAt.Equal(info.ExpiresAt) || info.ExpiresAt.Sub(me.Credential.CreatedAt) != time.Hour {
		t.Fatal("sidebar session has the wrong identity, permissions or lifetime")
	}
	path := "/v1/boards/" + c.Board + "/threads"
	if _, err := client.Do(t.Context(), yak.Request{Method: "GET", Path: path}, nil); err != nil {
		t.Fatal(err)
	}
	thread := domain.CreateThreadRequest{Channel: "general", Title: "Read-only check", Text: "Read-only check"}
	_, err = client.Do(t.Context(), yak.Request{Method: "POST", Path: path, Body: thread, IdempotencyKey: "sidebar-write-check"}, nil)
	var problem *yak.Problem
	if !errors.As(err, &problem) || problem.Status != http.StatusForbidden {
		t.Fatal("sidebar credential could post")
	}
	for _, args := range [][]string{nil, {"--url", c.URL + "/"}, {"--url", "https://other.invalid"}, {"--url", "http://127.0.0.1:1"}} {
		if out, err := sidebarCLI(t, dir, args...); err == nil || out != "" {
			t.Fatal("accepted a missing or mismatched origin")
		}
	}
}

func TestSidebarCommandRequiresRunningServer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "offline")
	if out, err := sidebarCLI(t, dir, "--url", "http://127.0.0.1:8080"); err == nil || out != "" {
		t.Fatal("offline helper created a session")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("offline helper created a board directory")
	}
}

func TestSidebarRejectsUnverifiedServer(t *testing.T) {
	for _, mode := range []string{"wrong proof", "old server", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			c := localConnection{Profile: Profile{Board: "test-board", Token: ids.Secret()}, LaunchSecret: ids.Secret()}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/local/probe" || r.Header.Get("Authorization") != "" || r.Header.Get("Yak-Sidebar-Proof") != "" {
					t.Error("helper sent a second request or authorization to an unverified service")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				switch mode {
				case "wrong proof":
					localJSON(w, map[string]string{"proof": "incorrect", "challenge": ids.Secret()})
				case "old server":
					localJSON(w, map[string]string{"proof": localSignature(c.LaunchSecret, r.URL.Query().Get("nonce"))})
				case "redirect":
					http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
				}
			}))
			defer srv.Close()
			c.URL = srv.URL
			if err := saveLocal(dir, c); err != nil {
				t.Fatal(err)
			}
			if out, err := sidebarCLI(t, dir, "--url", c.URL); err == nil || out != "" {
				t.Fatal("helper accepted a server that did not complete the identity check")
			}
		})
	}
}

func TestSidebarCommandDoesNotRedialAfterProbe(t *testing.T) {
	dir := t.TempDir()
	c := localConnection{Profile: Profile{Board: "test-board", Token: ids.Secret()}, LaunchSecret: ids.Secret()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/local/probe" || r.Header.Get("Authorization") != "" || r.Header.Get("Yak-Sidebar-Proof") != "" {
			t.Error("sent authorization on an unverified connection")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Connection", "close")
		localJSON(w, map[string]string{"proof": localSignature(c.LaunchSecret, r.URL.Query().Get("nonce")), "challenge": ids.Secret()})
	}))
	defer srv.Close()
	c.URL = srv.URL
	if err := saveLocal(dir, c); err != nil {
		t.Fatal(err)
	}
	if out, err := sidebarCLI(t, dir, "--url", c.URL); err == nil || out != "" {
		t.Fatal("helper used a replacement connection")
	}
}

func TestSidebarProofIsSingleUseAndConnectionBound(t *testing.T) {
	c, _ := startLocalCommand(t, t.TempDir())
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	challenge, err := c.probe(t.Context(), client, true)
	if err != nil {
		t.Fatal(err)
	}
	post := func(client *http.Client, proof string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", c.URL+"/local/sidebar-session", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Yak-Sidebar-Proof", proof)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		if res.StatusCode != want {
			t.Fatalf("issue session: got HTTP %d, want %d", res.StatusCode, want)
		}
	}
	proof := sidebarProof(c.LaunchSecret, challenge)
	post(localHTTP, proof, 401)
	post(client, "", 401)
	post(client, localSignature(c.LaunchSecret, challenge), 401)
	post(client, proof, 200)
	post(client, proof, 401)

	req, err := http.NewRequestWithContext(t.Context(), "GET", c.URL+"/local/probe?nonce="+strings.Repeat("/", 52), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatal("public probe signed a malformed nonce")
	}
}

func TestSidebarSessionHonorsConfiguredLifetime(t *testing.T) {
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "workspace.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := domain.DefaultConfig()
	cfg.CredentialMaxTTL = 10 * time.Minute
	svc := domain.New(db, cfg)
	w, err := svc.OpenLocalWorkspace(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	session, err := svc.LocalSidebarCredential(t.Context(), w)
	if err != nil {
		t.Fatal(err)
	}
	if ttl := session.Credential.ExpiresAt.Sub(session.Credential.CreatedAt); ttl != cfg.CredentialMaxTTL {
		t.Fatalf("sidebar TTL %v exceeds configured cap %v", ttl, cfg.CredentialMaxTTL)
	}
}

func TestLocalHostAtDefaultHTTPPort(t *testing.T) {
	server := &localServer{host: "[::1]:80"}
	handler := server.handler()
	for host, want := range map[string]int{"[::1]": 200, "[::1]:80": 200, "localhost": 200, "yak.localhost": 200, "yak.localhost:80": 200, "yak.localhost:8000": 403, "other.yak.localhost": 403, "[::1]:8000": 403, "example.com": 403} {
		req := httptest.NewRequest("GET", "http://"+host+"/viewer-config", nil)
		req.Header.Set("Origin", "http://"+host)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("host %s returned %d, want %d", host, rec.Code, want)
		}
	}
}
