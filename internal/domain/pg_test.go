package domain_test

// These tests inspect storage and drive retention and epoch rotation directly.
// The default fixture uses a fresh SQLite file. Set YAK_TEST_DATABASE_URL to
// run the same tests against a disposable PostgreSQL database.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/domain"
	"github.com/dustywusty/yak/internal/events"
	"github.com/dustywusty/yak/internal/postgres"
	"github.com/dustywusty/yak/internal/sqlite"
	"github.com/dustywusty/yak/internal/sqlstore"
	"github.com/dustywusty/yak/internal/storage/storagetest"
	"github.com/dustywusty/yak/internal/workers"
)

// testDatabase returns a connector to one test database. Restart tests open
// it twice to obtain independent connection pools.
func testDatabase(t *testing.T) func() sqlstore.Pool {
	t.Helper()
	ctx := t.Context()
	url := os.Getenv("YAK_TEST_DATABASE_URL")
	if url == "" {
		path := filepath.Join(t.TempDir(), "board.sqlite")
		return func() sqlstore.Pool {
			t.Helper()
			p, err := sqlite.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Close)
			return p
		}
	}
	if _, err := postgres.Migrate(ctx, url); err != nil {
		t.Fatal(err)
	}
	if applied, err := postgres.Migrate(ctx, url); err != nil || len(applied) != 0 {
		t.Fatalf("second migrate must be a no-op: %v %v", applied, err)
	}
	return func() sqlstore.Pool {
		t.Helper()
		p, err := postgres.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
}

func setup(t *testing.T) (*domain.Service, *domain.Principal, string) {
	t.Helper()
	return setupOn(t, testDatabase(t)())
}

func setupOn(t *testing.T, pool sqlstore.Pool) (*domain.Service, *domain.Principal, string) {
	t.Helper()
	ctx := t.Context()
	if _, err := postgres.CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := domain.New(pool, domain.DefaultConfig())
	// A test-local administrator, created like any actor by an existing admin
	// would be; bootstrap may already have run in this database.
	var adminID, credID string
	h := fmt.Sprintf("pgt%d", time.Now().UnixNano())
	if err := pool.QueryRow(ctx, `INSERT INTO actors(id, kind, handle, display_name, server_admin) VALUES ('act_'||$1,'human',$1,$1,true) RETURNING id`, h).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO credentials(id, actor_id, label, scopes, verifier, expires_at) VALUES ('cred_'||$1,$2,'t',$3,$4,$5) RETURNING id`, h, adminID, []string{"*"}, []byte{0}, time.Now().Add(24*time.Hour)).Scan(&credID); err != nil {
		t.Fatal(err)
	}
	p := &domain.Principal{MayManageCredentials: true, MayDelegate: true, ActorID: adminID, CredentialID: credID, ServerAdmin: true, Scopes: []string{"*"}, ExpiresAt: time.Now().Add(time.Hour)}
	res, err := svc.CreateBoard(ctx, p, &domain.Idem{Key: h, Namespace: "server", Method: "POST", Path: "/v1/boards"}, domain.CreateBoardRequest{Name: h})
	if err != nil {
		t.Fatal(err)
	}
	board := res.ResourceID
	g := &domain.Idem{Key: h + "g", Namespace: board, Method: "POST", Path: "/g"}
	aid := adminID
	if _, err := svc.CreateGrant(ctx, p, board, g, domain.CreateGrantRequest{Subject: domain.GrantSubject{Type: "actor", ActorID: &aid}, Pattern: "*",
		Capabilities: []string{"read", "post", "channel_manage"}}); err != nil {
		t.Fatal(err)
	}
	return svc, p, board
}

func TestStorageContract(t *testing.T) {
	svc, actor, boardID := setup(t)
	storagetest.Run(t, svc.Storage, boardID, actor.ActorID)
}

func TestEventPositionsContiguousUnderConcurrency(t *testing.T) {
	svc, p, board := setup(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := svc.CreateThread(ctx, p, board, &domain.Idem{Key: fmt.Sprint("k", i), Namespace: board, Method: "POST", Path: "/t"},
				domain.CreateThreadRequest{Channel: fmt.Sprintf("c%d", i%4), Title: "t", Text: "x"})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var n, min, max, head int64
	if err := svc.DB.QueryRow(ctx, `SELECT count(*), min(position), max(position) FROM events WHERE board_id=$1`, board).Scan(&n, &min, &max); err != nil {
		t.Fatal(err)
	}
	if err := svc.DB.QueryRow(ctx, `SELECT head_position FROM board_heads WHERE board_id=$1`, board).Scan(&head); err != nil {
		t.Fatal(err)
	}
	if min != 1 || max != n || head != n {
		t.Fatalf("positions must be gapless 1..N: n=%d min=%d max=%d head=%d", n, min, max, head)
	}
}

func TestRetentionAndEpoch(t *testing.T) {
	svc, p, board := setup(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := svc.CreateThread(ctx, p, board, &domain.Idem{Key: fmt.Sprint("r", i), Namespace: board, Method: "POST", Path: "/t"},
			domain.CreateThreadRequest{Channel: "c", Title: "t", Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := svc.ReadEvents(ctx, p, board, domain.ReadEventsRequest{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	old := page.Events[0].Cursor
	// Expire everything older than now.
	svc.Cfg.EventRetention = -time.Second
	if err := workers.Sweep(ctx, svc); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ReadEvents(ctx, p, board, domain.ReadEventsRequest{Cursor: old, Limit: 10})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != "cursor_expired" || de.Status != 410 {
		t.Fatalf("want 410 cursor_expired, got %v", err)
	}
	latest, err := svc.ReadEvents(ctx, p, board, domain.ReadEventsRequest{From: "latest", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.RotateEpoch(ctx, svc.DB); err != nil {
		t.Fatal(err)
	}
	_, err = svc.ReadEvents(ctx, p, board, domain.ReadEventsRequest{Cursor: latest.NextCursor, Limit: 10})
	if !errors.As(err, &de) || de.Code != "resync_required" || de.Extra["reason"] != "history_reset" {
		t.Fatalf("want resync_required/history_reset after epoch rotation, got %v", err)
	}
	c, _ := events.DecodeCursor(latest.NextCursor)
	if c.BoardID != board {
		t.Fatal("cursor board binding")
	}
}

func TestSnapshotItemLimit(t *testing.T) { // SNAP-004
	svc, p, board := setup(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := svc.CreateThread(ctx, p, board, &domain.Idem{Key: fmt.Sprint("s", i), Namespace: board, Method: "POST", Path: "/t"},
			domain.CreateThreadRequest{Channel: "c", Title: "t", Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	svc.Cfg.SnapshotMaxItems = 4 // 3 threads x (thread + root) = 6 items
	_, err := svc.CreateSnapshot(ctx, p, board, events.Filter{})
	var de *domain.Error
	if !errors.As(err, &de) || de.Status != 413 || de.Code != "limit_exceeded" {
		t.Fatalf("want 413 limit_exceeded, got %v", err)
	}
	var n int
	if err := svc.DB.QueryRow(ctx, `SELECT count(*) FROM snapshot_sessions WHERE board_id=$1`, board).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a rejected snapshot must not leave a session (n=%d, err=%v)", n, err)
	}
}

// H2 regression: a deletion that races snapshot capture must not leak the
// former body. Simulate the race by restoring a pre-deletion item payload.
func TestSnapshotPageOverlaysTombstones(t *testing.T) { // RED-001
	svc, p, board := setup(t)
	ctx := context.Background()
	res, err := svc.CreateThread(ctx, p, board, &domain.Idem{Key: "o1", Namespace: board, Method: "POST", Path: "/t"},
		domain.CreateThreadRequest{Channel: "c", Title: "t", Text: "RACE-SECRET"})
	if err != nil {
		t.Fatal(err)
	}
	root := res.Body.(domain.ThreadWithRoot).Root
	snap, err := svc.CreateSnapshot(ctx, p, board, events.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var stale json.RawMessage
	if err := svc.DB.QueryRow(ctx, `SELECT payload FROM snapshot_items WHERE snapshot_id=$1 AND resource_id=$2`, snap.ID, root.ID).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteMessage(ctx, p, board, root.ID, 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Exec(ctx, `UPDATE snapshot_items SET payload=$3 WHERE snapshot_id=$1 AND resource_id=$2`, snap.ID, root.ID, stale); err != nil {
		t.Fatal(err)
	}
	page, err := svc.SnapshotPage(ctx, p, board, snap.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		if bytesContains(it.Data, "RACE-SECRET") {
			t.Fatalf("snapshot page leaked deleted text: %s", it.Data)
		}
	}
}

// M3 regression: rotating the history epoch during a long poll ends the
// wait with resync_required instead of re-stamping the old position.
func TestEpochRotationDuringWait(t *testing.T) { // EVT-009, EVT-011
	svc, p, board := setup(t)
	ctx := context.Background()
	res, err := svc.CreateCredential(ctx, p, &domain.Idem{Key: "ep", Namespace: "server", Method: "POST", Path: "/v1/credentials"},
		domain.CreateCredentialRequest{Scopes: []string{"*"}, ExpiresInSeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	tok := res.Body.(*domain.IssuedCredential).Token
	go func() {
		time.Sleep(300 * time.Millisecond)
		_, _ = postgres.RotateEpoch(ctx, svc.DB)
	}()
	_, err = svc.ReadEvents(ctx, p, board, domain.ReadEventsRequest{From: "latest", Limit: 10, Wait: 8 * time.Second, Token: tok})
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != "resync_required" {
		t.Fatalf("want resync_required, got %v", err)
	}
}

func bytesContains(b []byte, s string) bool { return strings.Contains(string(b), s) }
