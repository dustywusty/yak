package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/sdk/go/yak"
)

// Start the actual up command on an ephemeral loopback port. Wait for proof
// from this process before using its owner credential.
func startLocalCommand(t *testing.T, dir string) (localConnection, func()) {
	t.Helper()
	return startLocalAt(t, dir, "127.0.0.1:0")
}

func startLocalAt(t *testing.T, dir, addr string) (localConnection, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cmd := upCmd()
	cmd.SetArgs([]string{"--data-dir", dir, "--listen", addr, "--no-open"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	done := make(chan error, 1)
	go func() {
		done <- cmd.ExecuteContext(ctx)
		close(done)
	}()
	stop := func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("yak up: %v", err)
			}
		case <-time.After(8 * time.Second):
			t.Error("yak up did not shut down")
		}
	}
	t.Cleanup(stop)
	deadline := time.After(10 * time.Second)
	for {
		if c, err := readLocal(dir); err == nil && c.verify(ctx) == nil {
			return c, stop
		}
		select {
		case err := <-done:
			t.Fatalf("yak up exited during startup: %v", err)
		case <-deadline:
			t.Fatal("yak up did not become ready")
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func TestReopenNamedBoard(t *testing.T) {
	dir := t.TempDir()
	c, _ := startLocalAt(t, dir, "yak.localhost:0")
	want := strings.Replace(c.URL, "127.0.0.1", boardHost, 1)
	link, err := reopenLocal(t.Context(), dir)
	if err != nil || c.BrowserURL != want || !strings.HasPrefix(link, want+"/#local=") {
		t.Fatal("reopening a named board did not use its browser origin")
	}
	// A different server at a stale browser address must not receive a launch key.
	other, _ := startLocalCommand(t, t.TempDir())
	c.BrowserURL = strings.Replace(other.URL, "127.0.0.1", boardHost, 1)
	if c.browserOrigin(t.Context()) != c.URL {
		t.Fatal("advertised another board's address")
	}
}

func TestUpLocalBoardLifecycle(t *testing.T) {
	dir := t.TempDir()
	c, stop := startLocalCommand(t, dir)
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "local.json"))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0600 {
			t.Fatalf("owner profile permissions %o", fi.Mode().Perm())
		}
	}
	wrong := c
	wrong.LaunchSecret = "wrong"
	if wrong.verify(t.Context()) == nil {
		t.Fatal("accepted an invalid server proof")
	}

	var out strings.Builder
	open := upCmd()
	open.SetOut(&out)
	open.SetErr(io.Discard)
	open.SetArgs([]string{"--data-dir", dir, "--no-open"})
	reopenCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := open.ExecuteContext(reopenCtx); err != nil {
		t.Fatal(err)
	}
	var key string
	for line := range strings.Lines(out.String()) {
		if k, ok := strings.CutPrefix(strings.TrimSpace(line), c.URL+"/#local="); ok {
			key = k
		}
	}
	if key == "" || strings.Contains(out.String(), c.Token) || strings.Contains(out.String(), c.LaunchSecret) {
		t.Fatal("expected a browser link to the running server without owner credentials")
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	session := func(method, key string) *http.Request {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"key": key})
		req, err := http.NewRequestWithContext(t.Context(), method, c.URL+"/local/session", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	type sessionInfo struct {
		Board string `json:"board_id"`
		Token string `json:"token"`
	}
	send := func(req *http.Request, want int) sessionInfo {
		t.Helper()
		res, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s local session: got %d, want %d", req.Method, res.StatusCode, want)
		}
		var result sessionInfo
		if want == 200 {
			if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if result.Board != c.Board || result.Token == "" || result.Token == c.Token {
				t.Fatal("incorrect browser identity")
			}
		}
		return result
	}
	req := session("POST", key)
	req.Host = "unrelated.invalid"
	send(req, 403)
	req = session("POST", key)
	req.Header.Set("Origin", "https://unrelated.invalid")
	send(req, 403)
	send(session("POST", key), 200)
	send(session("POST", key), 401)
	cookies := jar.Cookies(req.URL)
	reload := send(session("POST", ""), 200)
	client := yak.New(c.URL, reload.Token)
	var me domain.MeView
	if _, err := client.Do(t.Context(), yak.Request{Method: "GET", Path: "/v1/me"}, &me); err != nil {
		t.Fatal(err)
	}
	if me.Actor.ServerAdmin || me.Credential.MayManageCredentials || me.Credential.MayDelegate || !slices.Equal(me.Credential.BoardIDs, []string{c.Board}) {
		t.Fatal("browser credential exceeds its board privileges")
	}
	mint := yak.Request{Method: "POST", Path: "/v1/credentials", Body: domain.CreateCredentialRequest{Scopes: []string{"read"}}, IdempotencyKey: "up-test-credential"}
	if _, err := client.Do(t.Context(), mint, nil); !yak.IsCode(err, "credential_restricted") {
		t.Fatalf("browser credential issuance: %v", err)
	}
	create := domain.CreateTaskRequest{Thread: &domain.TaskThreadSpec{Title: "Keep this task", Text: "It must survive a restart.", Channel: "general"}}
	path := "/v1/boards/" + c.Board + "/tasks"
	var task domain.TaskView
	if _, err := client.Do(t.Context(), yak.Request{Method: "POST", Path: path, Body: create, IdempotencyKey: "up-test-task"}, &task); err != nil {
		t.Fatal(err)
	}
	if task.ID == "" {
		t.Fatal("task missing ID")
	}
	send(session("DELETE", ""), 204)
	stale := session("POST", "")
	for _, cookie := range cookies {
		stale.AddCookie(cookie)
	}
	send(stale, 401)

	stop()
	again, _ := startLocalCommand(t, dir)
	if again.Board != c.Board || again.Token != c.Token || again.LaunchSecret == c.LaunchSecret {
		t.Fatal("restart lost board or owner, or reused the launch secret")
	}
	var recovered domain.TaskView
	if _, err := yak.New(again.URL, again.Token).Do(t.Context(), yak.Request{Method: "GET", Path: path + "/" + task.ID}, &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered.ID != task.ID || recovered.Title != create.Thread.Title {
		t.Fatal("restart lost the task")
	}
}

// Browsers may preconnect to loopback and never send a request on the socket.
func TestUpClosesBrowserPreconnection(t *testing.T) {
	c, stop := startLocalCommand(t, t.TempDir())
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(c.URL, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// A probe on a different connection ensures the server is still accepting.
	if err := c.verify(t.Context()); err != nil {
		t.Fatal(err)
	}
	stop()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := conn.Read(b[:]); err != io.EOF {
		t.Fatalf("idle connection after stopping: %v", err)
	}
}

// Selecting an endpoint or a named login must never attach the local owner's
// credential to another server.
func TestLocalProfileSelection(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAK_CONFIG", filepath.Join(dir, "login.json"))
	t.Setenv("YAK_DATA_DIR", dir)
	for _, suffix := range []string{"URL", "PROFILE", "BOARD", "TOKEN", "TOKEN_FILE"} {
		t.Setenv("YAK_"+suffix, "")
		t.Setenv("ABBY_"+suffix, "")
	}
	c, _ := startLocalCommand(t, dir)
	assertProfile := func(want Profile) {
		t.Helper()
		got, err := resolved()
		if err != nil || got != want {
			t.Fatalf("wrong profile for %s: %v", want.URL, err)
		}
	}

	assertProfile(c.Profile)
	hosted := Profile{URL: "https://team.example", Board: "hosted-board", Token: "hosted-token"}
	t.Setenv("YAK_URL", hosted.URL)
	assertProfile(Profile{URL: hosted.URL})
	t.Setenv("YAK_PROFILE", "local")
	if _, err := resolved(); err == nil {
		t.Fatal("allowed a local-owner endpoint override")
	}

	t.Setenv("YAK_URL", "")
	t.Setenv("YAK_PROFILE", "")
	if err := saveConfig(&Config{Current: "team", Profiles: map[string]Profile{"team": hosted}}); err != nil {
		t.Fatal(err)
	}
	assertProfile(hosted)
	t.Setenv("YAK_PROFILE", "local")
	assertProfile(c.Profile)
	alias := strings.Replace(c.URL, "127.0.0.1", boardHost, 1)
	t.Setenv("YAK_URL", alias)
	assertProfile(Profile{URL: alias, Token: c.Token, Board: c.Board})
	out, err := sidebarCLI(t, dir, "--url", alias)
	var info sidebarSessionInfo
	if err != nil || json.Unmarshal([]byte(out), &info) != nil || info.Endpoint != alias || info.BoardID != c.Board {
		t.Fatal("sidebar could not authenticate at the named loopback origin")
	}
}
