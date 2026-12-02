package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/dustywusty/yak/sdk/go/yak"
)

type orcaSubscription struct {
	Actor      string `json:"actor_id"`
	Board      string `json:"board_id"`
	Session    string `json:"session_id"`
	Generation string `json:"generation"`
}

type orcaWatch struct {
	actor, board, handle, base string
}

func orcaNotifyCmd() *cobra.Command {
	c := &cobra.Command{Use: "orca", Short: "Control reply nudges to your local Orca session"}
	for action, description := range map[string]string{
		"on":     "Enable reply nudges for this Orca session",
		"off":    "Stop reply nudges for this agent and board",
		"status": "Show the reply watcher and its Orca session",
	} {
		c.AddCommand(&cobra.Command{Use: action, Args: cobra.NoArgs, Short: description, RunE: func(cmd *cobra.Command, _ []string) error {
			w, err := selectedOrcaWatch()
			if err != nil {
				return err
			}
			return w.control(cmd, action)
		}})
	}
	c.AddCommand(&cobra.Command{Use: "watch", Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		w, err := selectedOrcaWatch()
		if err != nil {
			return err
		}
		return w.run(cmd.Context())
	}})
	return c
}

// Status and opt-out work even after the server or the session has stopped.
// The private handle, original endpoint, actor and exact board identify one
// subscription. Enabling and running it additionally require live verification.
func selectedOrcaWatch() (orcaWatch, error) {
	if gf.agent == "" {
		return orcaWatch{}, usage("select a saved local agent with --agent HANDLE")
	}
	b, err := savedAgentBinding()
	if err != nil {
		return orcaWatch{}, err
	}
	if !b.hasLocalEndpoint() {
		return orcaWatch{}, usage("Orca reply nudges require a local Yak board")
	}
	board := b.board
	if gf.board != "" {
		board = gf.board
	}
	if !mcpPathID(board) {
		return orcaWatch{}, usage("select one board ID")
	}
	dir, err := agentsDir(false)
	if err != nil {
		return orcaWatch{}, err
	}
	key := sha256.Sum256([]byte(b.client.BaseURL + "\x00" + b.actor + "\x00" + board))
	return orcaWatch{actor: b.actor, board: board, handle: b.handle, base: filepath.Join(dir, b.handle, fmt.Sprintf("orca-%x", key))}, nil
}

var orcaSessionUUID = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

func currentOrcaSession() (cli, session string, err error) {
	id := strings.TrimPrefix(os.Getenv("ORCA_AGENT_SESSION_ID"), "orca_session_id:")
	if !orcaSessionUUID.MatchString(id) {
		return "", "", usage("enable reply nudges from the intended Orca agent session")
	}
	cli = os.Getenv("ORCA_CLI_COMMAND")
	if !filepath.IsAbs(cli) {
		return "", "", usage("the Orca session must provide an absolute ORCA_CLI_COMMAND")
	}
	info, err := os.Stat(cli)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", "", usage("the Orca session must provide an executable ORCA_CLI_COMMAND")
	}
	return cli, "orca_session_id:" + strings.ToLower(id), nil
}

func openOrcaLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errors.New("expected a private Orca watcher lock")
	}
	return f, nil
}

func tryOrcaLock(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

func waitOrcaLock(ctx context.Context, f *os.File) error {
	for {
		ok, err := tryOrcaLock(f)
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (w orcaWatch) read() (orcaSubscription, error) {
	var sub orcaSubscription
	data, err := privateRead(w.base + ".json")
	if err != nil {
		return sub, err
	}
	if json.Unmarshal(data, &sub) != nil || sub.Actor != w.actor || sub.Board != w.board || sub.Generation == "" || sub.Session == "" {
		return orcaSubscription{}, errors.New("invalid saved Orca reply subscription")
	}
	return sub, nil
}

func (w orcaWatch) control(cmd *cobra.Command, action string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
	defer cancel()
	management, err := openOrcaLock(w.base + ".lock")
	if err != nil {
		return err
	}
	defer management.Close()
	if err := waitOrcaLock(ctx, management); err != nil {
		return err
	}
	worker, err := openOrcaLock(w.base + ".worker")
	if err != nil {
		return err
	}
	defer worker.Close()
	free, err := tryOrcaLock(worker)
	if err != nil {
		return err
	}
	sub, err := w.read()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	state := "off"
	if sub.Session != "" {
		state = "stopped"
		if !free {
			state = "starting"
			data, err := privateRead(w.base + ".ready")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if string(data) == sub.Generation {
				state = "on"
			}
		}
	} else if !free {
		state = "stopping"
	}

	switch action {
	case "on":
		cli, session, err := currentOrcaSession()
		if err != nil {
			return err
		}
		if sub.Session != "" && session != sub.Session {
			return usage("another Orca session owns this opt-in. Run inbox orca off before enabling a different session")
		}
		if _, _, err := verifiedAgentBinding(ctx, w.board); err != nil {
			return err
		}
		if _, err := verifyOrcaNudgeTarget(ctx, cli, session); err != nil {
			return err
		}
		if state != "on" {
			if !free {
				return errors.New("watcher is starting or stopping. Check inbox orca status")
			}
			sub = orcaSubscription{Actor: w.actor, Board: w.board, Session: session, Generation: yak.NewIdempotencyKey()}
			if err := publishPrivate(w.base+".json", true, func(out io.Writer) error { return json.NewEncoder(out).Encode(sub) }); err != nil {
				return err
			}
			if err := w.start(ctx, worker); err != nil {
				if disable := w.disable(); disable != nil {
					return disable
				}
				return err
			}
			state = "on"
		}
	case "off":
		if err := w.disable(); err != nil {
			return err
		}
		if !free {
			if err := waitOrcaLock(ctx, worker); err != nil {
				return fmt.Errorf("opt-out saved. Waiting for the watcher to finish: %w", err)
			}
		}
		sub.Session = ""
		state = "off"
	}
	if gf.json {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"status": state, "board_id": w.board, "actor_id": w.actor, "session_id": sub.Session})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Orca reply nudges %s for %s on %s", state, w.handle, w.board)
	if sub.Session != "" {
		fmt.Fprintf(cmd.OutOrStdout(), " (%s)", sub.Session)
	}
	fmt.Fprintln(cmd.OutOrStdout())
	return nil
}

// Open the private cancellation FIFO before reading the subscription. If
// opt-out raced startup, either the missing state or its stop byte wins.
func (w orcaWatch) stopPipe(mode int) (*os.File, error) {
	path := w.base + ".stop"
	if mode == os.O_RDWR {
		if err := syscall.Mkfifo(path, 0600); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, mode|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errors.New("expected a private Orca watcher cancellation pipe")
	}
	return f, nil
}

func (w orcaWatch) disable() error {
	for _, suffix := range []string{".json", ".ready"} {
		if err := os.Remove(w.base + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	pipe, err := w.stopPipe(os.O_WRONLY)
	switch {
	case err == nil:
		defer pipe.Close()
		if _, err := pipe.Write([]byte{1}); err != nil && !errors.Is(err, syscall.EPIPE) {
			return err
		}
	case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENXIO):
		// No watcher has opened this FIFO.
	default:
		return err
	}
	return syncDirectory(filepath.Dir(w.base))
}

// The child inherits the already-held worker lock and one end of a readiness
// pipe. Neither PID reuse nor a restarted Orca session can authorize a send.
func (w orcaWatch) start(ctx context.Context, worker *os.File) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	r, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	defer writer.Close()
	cmd := exec.Command(bin, "--agent", w.handle, "--board", w.board, "inbox", "orca", "watch")
	cmd.ExtraFiles = []*os.File{worker, writer}
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "YAK_") && !strings.HasPrefix(v, "ABBY_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	writer.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = r.SetReadDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = r.Close() })
	defer stop()
	var marker [1]byte
	if _, err := io.ReadFull(r, marker[:]); err != nil || marker[0] != '1' {
		return errors.New("the Orca reply watcher could not verify the session and establish its inbox baseline")
	}
	return nil
}

func (w orcaWatch) run(ctx context.Context) error {
	lock := os.NewFile(3, "worker-lock")
	ready := os.NewFile(4, "ready")
	if lock == nil || ready == nil {
		return errors.New("start this watcher using inbox orca on")
	}
	defer lock.Close()
	defer ready.Close()
	// Orca commands started by the watcher must never inherit these descriptors.
	syscall.CloseOnExec(int(lock.Fd()))
	syscall.CloseOnExec(int(ready.Fd()))
	actual, err := lock.Stat()
	expected, e := os.Lstat(w.base + ".worker")
	pipe, p := ready.Stat()
	if err != nil || e != nil || p != nil || !os.SameFile(actual, expected) || pipe.Mode()&os.ModeNamedPipe == 0 {
		return errors.New("start this watcher using inbox orca on")
	}
	if held, err := tryOrcaLock(lock); !held || err != nil {
		return errors.New("a watcher already holds this subscription")
	}
	stop, err := w.stopPipe(os.O_RDWR)
	if err != nil {
		return err
	}
	defer stop.Close()
	sub, err := w.read()
	if err != nil {
		return err
	}
	cli, session, err := currentOrcaSession()
	if err != nil || sub.Session != session {
		return errors.New("the watcher must run in the opted-in Orca session")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Some platforms cannot poll named FIFOs with Go's runtime poller.
	// Use a blocking read and wake it explicitly when the event loop returns.
	if err := syscall.SetNonblock(int(stop.Fd()), false); err != nil {
		return err
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		var stopByte [1]byte
		_, _ = stop.Read(stopByte[:])
		cancel()
	}()
	defer func() {
		_, _ = stop.Write([]byte{1})
		<-stopped
	}()

	b, _, err := verifiedAgentBinding(ctx, w.board)
	if err != nil {
		return err
	}
	if b.actor != sub.Actor || b.board != sub.Board {
		return errors.New("selected agent and board changed")
	}
	return runOrcaNudges(ctx, b, cli, session, func() {
		if err := publishPrivate(w.base+".ready", true, func(out io.Writer) error { _, err := io.WriteString(out, sub.Generation); return err }); err != nil {
			cancel()
			return
		}
		if _, err := ready.Write([]byte{'1'}); err != nil {
			cancel()
		}
		ready.Close()
	})
}
