package main

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/dustywusty/yak/internal/ids"
	"github.com/dustywusty/yak/internal/sqlite"
	"github.com/dustywusty/yak/internal/workers"
	"github.com/gofrs/flock"
	"github.com/spf13/cobra"
)

type localConnection struct {
	Profile
	LaunchSecret string `json:"launch_secret"`
	BrowserURL   string `json:"browser_url,omitempty"`
}

func localDir() (string, error) {
	if d := os.Getenv("YAK_DATA_DIR"); d != "" {
		return filepath.Abs(d)
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "yak"), nil
	}
	if runtime.GOOS == "linux" {
		home, err := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "yak"), err
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "Yak"), err
}

func readLocal(dir string) (localConnection, error) {
	var c localConnection
	b, err := os.ReadFile(filepath.Join(dir, "local.json"))
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() || u.User != nil || u.Port() == "" || c.URL != "http://"+u.Host || c.Token == "" || c.LaunchSecret == "" {
		return c, errors.New("invalid local Yak connection file")
	}
	if c.BrowserURL != "" && c.BrowserURL != boardOrigin && c.BrowserURL != boardOrigin+":"+u.Port() {
		return c, errors.New("invalid local Yak browser address")
	}
	return c, nil
}

func saveLocal(dir string, c localConnection) error {
	f, err := os.CreateTemp(dir, ".connection-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(c); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, "local.json"))
}

// Only send privileges to the process that created this private connection file.
// An unrelated service can occupy the old loopback port after Yak stops.
var localTransport = &http.Transport{DialContext: dialLocal}
var localHTTP = &http.Client{Timeout: 2 * time.Second, Transport: localTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (c localConnection) browserOrigin(ctx context.Context) string {
	if c.BrowserURL != "" {
		check := c
		check.URL = c.BrowserURL
		if check.verify(ctx) == nil {
			return c.BrowserURL
		}
	}
	return strings.TrimSuffix(c.Profile.URL, ":80")
}

// A browser may choose either loopback family. Check the IPv6 side of the
// port-80 bridge too, before printing a link containing a browser sign-in key.
func (c localConnection) verifyAlias(ctx context.Context) bool {
	c.URL = boardOrigin
	if c.verify(ctx) != nil {
		return false
	}
	t := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp6", "[::1]:80")
	}}
	defer t.CloseIdleConnections()
	client := *localHTTP
	client.Transport = t
	_, err := c.probe(ctx, &client, false)
	return err == nil || ipv6Unavailable(err)
}

func (c localConnection) forOrigin(origin string) (localConnection, bool) {
	if origin == c.URL || origin == strings.TrimSuffix(c.URL, ":80") {
		return c, true
	}
	u, _ := url.Parse(c.URL) // readLocal validated the numeric origin.
	if origin == strings.TrimSuffix(boardOrigin+":"+u.Port(), ":80") || (origin == boardOrigin && c.BrowserURL == boardOrigin) {
		c.URL = origin
		return c, true
	}
	return c, false
}

func (c localConnection) verify(ctx context.Context) error {
	_, err := c.probe(ctx, localHTTP, false)
	return err
}

func (c localConnection) probe(ctx context.Context, client *http.Client, sidebar bool) (string, error) {
	nonce := ids.Secret()
	target := c.URL + "/local/probe?nonce=" + nonce
	if sidebar {
		target += "&sidebar=1"
	}
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var result struct{ Proof, Challenge string }
	body, err := io.ReadAll(io.LimitReader(res.Body, 1024))
	if res.StatusCode != http.StatusOK || err != nil || json.Unmarshal(body, &result) != nil || !hmac.Equal([]byte(result.Proof), []byte(localSignature(c.LaunchSecret, nonce))) {
		return "", errors.New("local Yak did not answer its identity check")
	}
	if sidebar && !localNoncePattern.MatchString(result.Challenge) {
		return "", errors.New("this local Yak server does not support sidebar sessions")
	}
	return result.Challenge, nil
}

func reopenLocal(ctx context.Context, dir string) (string, error) {
	var lastErr error
	for attempts := 0; attempts < 25; attempts++ {
		c, err := readLocal(dir)
		if err == nil {
			err = c.verify(ctx)
		}
		if err == nil {
			req, err := http.NewRequestWithContext(ctx, "POST", c.URL+"/local/open", nil)
			if err != nil {
				return "", err
			}
			req.Header.Set("Authorization", "Bearer "+c.LaunchSecret)
			res, err := localHTTP.Do(req)
			if err != nil {
				return "", err
			}
			defer res.Body.Close()
			var result struct{ Key string }
			if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1024)).Decode(&result) != nil || result.Key == "" {
				return "", errors.New("could not reopen the running Yak board")
			}
			return c.browserOrigin(ctx) + "/#local=" + result.Key, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(120 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("another Yak process owns %s: %w", dir, lastErr)
}

func showBoard(out io.Writer, link string, noOpen bool) {
	fmt.Fprintln(out, "Open your board in a browser with the single-use link below (valid for 10 minutes). The Orca sidebar signs in automatically.")
	fmt.Fprintln(out, link)
	if noOpen {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		cmd = exec.Command("xdg-open", link)
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func upCmd() *cobra.Command {
	var dir, addr string
	var noOpen, sidebarSession bool
	cmd := &cobra.Command{Use: "up", Short: "Open your local board and save it in SQLite", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dir == "" {
				var err error
				dir, err = localDir()
				if err != nil {
					return err
				}
			}
			dir, err := filepath.Abs(dir)
			if err != nil {
				return err
			}
			if sidebarSession {
				expected, _ := cmd.Flags().GetString("url")
				if expected == "" {
					return usage("--sidebar-session requires --url with the local Yak origin")
				}
				return printSidebarSession(cmd.Context(), cmd.OutOrStdout(), dir, expected)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return fmt.Errorf("use a loopback host and port: %w", err)
			}
			useAlias := !cmd.Flags().Changed("listen")
			namedListen := host == boardHost
			if host == "localhost" || namedListen {
				host = "127.0.0.1"
			}
			if !net.ParseIP(host).IsLoopback() {
				return usage("yak up requires a loopback listen address")
			}
			addr = net.JoinHostPort(host, port)
			if err = os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			lock := flock.New(filepath.Join(dir, "server.lock"), flock.SetPermissions(0600))
			defer lock.Close()
			ok, err := lock.TryLock()
			if err != nil {
				return err
			}
			if !ok {
				link, err := reopenLocal(ctx, dir)
				if err != nil {
					return err
				}
				showBoard(cmd.OutOrStdout(), link, noOpen)
				return nil
			}
			previous, err := readLocal(dir)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("read local connection: %w", err)
			}
			if !cmd.Flags().Changed("listen") && previous.URL != "" {
				u, _ := url.Parse(previous.URL)
				addr = u.Host
			}
			ln, err := net.Listen("tcp", addr)
			if errors.Is(err, syscall.EADDRINUSE) && !cmd.Flags().Changed("listen") {
				ln, err = net.Listen("tcp", net.JoinHostPort(host, "0"))
			}
			if err != nil {
				return fmt.Errorf("listen on %s: %w", addr, err)
			}
			defer ln.Close()
			dbPath := filepath.Join(dir, "board.sqlite3")
			if previous.Token != "" {
				if _, err = os.Stat(dbPath); err != nil {
					return fmt.Errorf("open existing board: %w", err)
				}
			}
			pool, err := sqlite.Open(ctx, dbPath)
			if err != nil {
				return err
			}
			defer pool.Close()
			svc, err := configuredService(pool)
			if err != nil {
				return err
			}
			workspace, err := svc.OpenLocalWorkspace(ctx, previous.Token, previous.Board)
			if err != nil {
				return fmt.Errorf("open local workspace: %w", err)
			}
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelWarn}))
			server := &localServer{svc: svc, workspace: workspace, host: ln.Addr().String(), secret: ids.Secret(), cookieName: "yak_" + workspace.BoardID, log: log, links: map[string]time.Time{}, sessions: map[string]time.Time{}}
			base := "http://" + server.host
			conn := localConnection{Profile: Profile{URL: base, Token: workspace.Token, Board: workspace.BoardID}, LaunchSecret: server.secret}
			live, cancel := context.WithCancel(ctx)
			defer cancel()
			go workers.Run(live, svc, log, time.Minute)
			go workers.RunClaimExpiry(live, svc, log, 10*time.Second)
			srv := &http.Server{Handler: server.handler(), ConnContext: withSidebarChallenge, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 45 * time.Second, IdleTimeout: 120 * time.Second, BaseContext: func(net.Listener) context.Context { return live }}
			done := make(chan error, 1)
			go func() { done <- srv.Serve(ln) }()
			defer srv.Close()
			host, port, _ = net.SplitHostPort(server.host)
			if (useAlias || namedListen) && host == "127.0.0.1" {
				// Reserve the same port on both families before advertising a
				// hostname. Browsers can prefer ::1 even on an IPv4-first host.
				other, err := net.Listen("tcp6", net.JoinHostPort("::1", port))
				if err == nil {
					go func() { _ = srv.Serve(other) }()
				}
				if err == nil || ipv6Unavailable(err) {
					conn.BrowserURL = strings.TrimSuffix(boardOrigin+":"+port, ":80")
				}
			}
			if useAlias && port != "80" {
				if listeners, closeAlias, err := listenBoardAlias(dir); err == nil {
					for _, alias := range listeners {
						go func() { _ = srv.Serve(alias) }()
					}
					if conn.verifyAlias(ctx) {
						conn.BrowserURL = boardOrigin
						defer closeAlias()
					} else {
						closeAlias()
					}
				}
				if conn.BrowserURL != boardOrigin {
					fmt.Fprintln(cmd.ErrOrStderr(), "Port 80 is unavailable. Use the board address below.")
				}
			}
			if err = saveLocal(dir, conn); err != nil {
				return err
			}
			browser := conn.browserOrigin(ctx)
			fmt.Fprintf(cmd.OutOrStdout(), "Yak is running at %s\nBoard saved in %s\n", browser, dbPath)
			showBoard(cmd.OutOrStdout(), browser+"/#local="+server.launchKey(), noOpen)
			fmt.Fprintln(cmd.OutOrStdout(), "Run yak up again to reopen. Press Ctrl-C here to stop.")
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
			}
			cancel()
			drain, end := context.WithTimeout(context.Background(), 5*time.Second)
			defer end()
			err = srv.Shutdown(drain)
			if errors.Is(err, context.DeadlineExceeded) {
				// A browser can leave a preconnection open without sending a
				// request. Close remaining sockets before releasing the board.
				return srv.Close()
			}
			return err
		}}
	cmd.Flags().StringVar(&dir, "data-dir", "", "local board directory (env YAK_DATA_DIR)")
	cmd.Flags().StringVar(&addr, "listen", "127.0.0.1:8080", "loopback address and port")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the board link without opening a browser")
	cmd.Flags().BoolVar(&sidebarSession, "sidebar-session", false, "issue a read-only session for the running local Orca sidebar")
	_ = cmd.Flags().MarkHidden("sidebar-session")
	return cmd
}
