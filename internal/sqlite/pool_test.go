package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dustywusty/yak/internal/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func openTestPool(t *testing.T, path string) *Pool {
	t.Helper()
	p, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestBoundValues(t *testing.T) {
	p := openTestPool(t, filepath.Join(t.TempDir(), "board #1?.db"))
	ctx := t.Context()
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("example", 3600))
	raw := json.RawMessage(`{"label":"hello"}`)
	blob := []byte{0xff, 0, 0xbe}
	var ts time.Time
	var opt *time.Time
	var absent, list, empty []string
	var value map[string]string
	var binary []byte
	if err := p.QueryRow(ctx, `SELECT $6,$1,$5,$4,$3,$2,$7`, &at, raw, []string{}, []string{"a,b", "b"}, []string(nil), at, blob).
		Scan(&ts, &opt, &absent, &list, &empty, &value, &binary); err != nil {
		t.Fatal(err)
	}
	if !at.Equal(ts) || opt == nil || !at.Equal(*opt) || absent != nil || empty == nil || len(empty) != 0 || !reflect.DeepEqual(list, []string{"a,b", "b"}) || value["label"] != "hello" || !bytes.Equal(binary, blob) {
		t.Fatalf("round trip: %v %v %#v %#v %#v %v %x", ts, opt, absent, list, empty, value, binary)
	}
	if err := p.QueryRow(ctx, `SELECT NULL`).Scan(&opt); err != nil || opt != nil {
		t.Fatalf("nullable timestamp: %v, %v", opt, err)
	}
	if err := p.QueryRow(ctx, `SELECT 1 WHERE FALSE`).Scan(new(int)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing row: %v", err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO board_heads(board_id) VALUES ('missing')`); err == nil {
		t.Fatal("foreign key violation succeeded")
	} else {
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "23503" {
			t.Fatal(err)
		}
	}
}

func TestSnapshotsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.db")
	p := openTestPool(t, path)
	ctx := t.Context()
	const get = "SELECT history_epoch FROM server_state"
	var original, observed string
	reader, err := p.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(ctx)
	if err := reader.QueryRow(ctx, get).Scan(&original); err != nil {
		t.Fatal(err)
	}
	writer, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	const set = "UPDATE server_state SET history_epoch=$1"
	if tag, err := writer.Exec(ctx, set, "second"); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("update: %v %v", tag, err)
	}
	// A queued second writer can cancel without running a callback or
	// disturbing the transaction holding the write connection.
	timeout, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancel()
	if _, err := p.Begin(timeout); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for writer: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRow(ctx, get).Scan(&observed); err != nil || observed != original {
		t.Fatalf("snapshot changed: %q vs %q, %v", observed, original, err)
	}
	if _, err := reader.Exec(ctx, set, "third"); err == nil {
		t.Fatal("write inside read-only transaction")
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p = openTestPool(t, path)
	if err := p.QueryRow(ctx, get).Scan(&observed); err != nil || observed != "second" {
		t.Fatalf("bad epoch after reopen: %q, %v", observed, err)
	}
}

func TestUnrecognizedStores(t *testing.T) {
	for _, stmt := range []string{
		"CREATE TABLE other_app (id INTEGER)",
		"PRAGMA application_id=123456",
		"PRAGMA application_id=1499556657; PRAGMA user_version=99", // Yak1, future version
	} {
		t.Run(stmt, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "existing.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if p, err := Open(t.Context(), path); err == nil {
				p.Close()
				t.Fatal("unrecognized file accepted")
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("existing file changed: %v", err)
			}
		})
	}
}

func TestConcurrentInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "first-open.db")
	start := make(chan struct{})
	type result struct {
		epoch string
		err   error
	}
	results := make(chan result, 4)
	for range cap(results) {
		go func() {
			<-start
			p, err := Open(t.Context(), path)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer p.Close()
			var epoch string
			err = p.QueryRow(t.Context(), "SELECT history_epoch FROM server_state").Scan(&epoch)
			results <- result{epoch, err}
		}()
	}
	close(start)
	var first string
	for range cap(results) {
		got := <-results
		if got.err != nil {
			t.Error(got.err)
		} else if first == "" {
			first = got.epoch
		} else if first != got.epoch {
			t.Errorf("concurrent initialization produced different epochs %q and %q", first, got.epoch)
		}
	}
}

func TestUpgradeV1AgentInvites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// schemaSQL is the original on-disk schema. A real v1 workspace has a
	// stable history epoch and existing credentials without a channel ceiling.
	if _, err := db.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA application_id=1499556657; PRAGMA user_version=1;
		INSERT INTO server_state(history_epoch) VALUES ('existing');
		INSERT INTO actors(id,kind,handle,display_name) VALUES ('owner','human','me','Me');
		INSERT INTO credentials(id,actor_id,scopes,verifier,expires_at) VALUES ('old','owner','["*"]',x'00','later')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		p := openTestPool(t, path)
		var version, invites int
		var epoch string
		var ceiling *string
		if err := p.QueryRow(t.Context(), `SELECT (SELECT user_version FROM pragma_user_version), history_epoch,
			(SELECT channel_path FROM credentials WHERE id='old'), (SELECT count(*) FROM agent_invites) FROM server_state`).Scan(&version, &epoch, &ceiling, &invites); err != nil {
			t.Fatal(err)
		}
		if version != schemaVersion || epoch != "existing" || ceiling != nil || invites != 0 {
			t.Fatalf("unexpected upgraded store: version=%d epoch=%q ceiling=%v invites=%d", version, epoch, ceiling, invites)
		}
		p.Close()
	}
}

func TestUpgradeV2KnowledgeLinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v2.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaSQL + agentInviteSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA application_id=1499556657; PRAGMA user_version=2; INSERT INTO server_state(history_epoch) VALUES ('kept')"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		p := openTestPool(t, path)
		var version, record, count int
		var epoch string
		if err := p.QueryRow(t.Context(), "SELECT (SELECT user_version FROM pragma_user_version), (SELECT max(version) FROM schema_migrations), (SELECT count(*) FROM knowledge_links), history_epoch FROM server_state").Scan(&version, &record, &count, &epoch); err != nil {
			t.Fatal(err)
		}
		if version != schemaVersion || record != postgres.RequiredVersion() || count != 0 || epoch != "kept" {
			t.Fatalf("v%d records%d links%d epoch %q", version, record, count, epoch)
		}
		p.Close()
	}
}

func TestUpgradeV3PreservesInboxReceipts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaSQL + agentInviteSQL + knowledgeLinksSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA application_id=1499556657; PRAGMA user_version=3;
		INSERT INTO server_state(history_epoch) VALUES ('epoch');
		INSERT INTO actors(id,kind,handle,display_name) VALUES ('a','agent','agent','Agent');
		INSERT INTO credentials(id,actor_id,scopes,verifier,expires_at) VALUES ('c','a','["*"]',x'00','later');
		INSERT INTO boards(id,name,owner_actor_id) VALUES ('b','Board','a');
		INSERT INTO channels(id,board_id,path,access_mode,created_by) VALUES ('ch','b','work','inherited','a');
		INSERT INTO threads(id,board_id,channel_id,title,root_message_id,created_by,last_message_id,created_position,activity_position)
		    VALUES ('t','b','ch','Title','m','a','m',1,1);
		INSERT INTO messages(id,board_id,thread_id,seq,author_actor_id,credential_id,text) VALUES ('m','b','t',1,'a','c','body');
		INSERT INTO actor_inboxes(board_id,actor_id,head_position,ack_position) VALUES ('b','a',1,1);
		INSERT INTO inbox_items VALUES ('i','b','a',1,'mention','m','m','t','2026-11-01T00:00:00Z');
		INSERT INTO inbox_cursors VALUES ('i1.saved','b','a',1,'epoch','policy');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p := openTestPool(t, path)
	var kind, token string
	var pos, head, ack int
	if err := p.QueryRow(t.Context(), `SELECT source_kind,i.position,head_position,ack_position,token
		FROM inbox_items i JOIN actor_inboxes USING (board_id,actor_id) JOIN inbox_cursors c
		ON c.board_id=i.board_id AND c.actor_id=i.actor_id AND c.position=i.position WHERE i.id='i'`).Scan(&kind, &pos, &head, &ack, &token); err != nil {
		t.Fatal(err)
	}
	if kind != "mention" || pos != 1 || head != 1 || ack != 1 || token != "i1.saved" {
		t.Fatalf("legacy inbox changed: kind %q, position %d, head %d, ack %d, token %q", kind, pos, head, ack, token)
	}
}
