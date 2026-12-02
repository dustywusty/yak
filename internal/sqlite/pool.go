// Package sqlite stores a local Yak server in a single SQLite database.
package sqlite

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dustywusty/yak/internal/postgres"
)

//go:embed schema.sql
var schemaSQL string

//go:embed 0002_agent_invites.sql
var agentInviteSQL string

//go:embed 0003_knowledge_links.sql
var knowledgeLinksSQL string

//go:embed 0004_reply_inbox.sql
var replyInboxSQL string

//go:embed 0005_board_links.sql
var boardLinksSQL string

const (
	applicationID = 0x59616b31 // "Yak1"
	schemaVersion = 5
)

// Pool serializes local writes on one connection. WAL allows existing readers
// to finish on their original snapshot while the writer commits.
type Pool struct {
	queries
	reader, writer *sql.DB
}

// Open creates a new database or opens an existing Yak file. The application
// identifier protects unrelated SQLite databases from initialization.
func Open(ctx context.Context, path string) (_ *Pool, err error) {
	if path == "" {
		return nil, errors.New("a SQLite database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// Set permissions at creation. SQLite inherits the mode for its journal.
	file, err := os.OpenFile(abs, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	if !strings.HasPrefix(u.Path, "/") { // Windows drive letter
		u.Path = "/" + u.Path
	}
	u.RawQuery = "mode=rw&_txlock=immediate&_foreign_keys=1&_busy_timeout=5000&_synchronous=FULL"
	w, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			w.Close()
		}
	}()
	if err := migrate(ctx, w); err != nil {
		return nil, fmt.Errorf("opening Yak database %q: %w", abs, err)
	}
	var journal string
	if err := w.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
		return nil, err
	}
	if journal != "wal" {
		return nil, fmt.Errorf("SQLite could not enable WAL for %q (journal mode %q)", abs, journal)
	}

	u.RawQuery = "mode=ro&_query_only=1&_foreign_keys=1&_busy_timeout=5000"
	r, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	if err := r.PingContext(ctx); err != nil {
		r.Close()
		return nil, err
	}
	return &Pool{queries: queries{r, w}, reader: r, writer: w}, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	// BEGIN IMMEDIATE protects the version check as well as schema creation
	// when two processes open the same new file concurrently.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var app, version int
	if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch {
	case app == 0 && version == 0:
		var occupied bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema)").Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return errors.New("existing SQLite file contains a different database")
		}
		if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
			return fmt.Errorf("initialize schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO server_state(history_epoch) VALUES (?)", postgres.NewEpoch()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d", applicationID)); err != nil {
			return err
		}
		version = 1
	case app != applicationID:
		return errors.New("existing SQLite file is not a Yak database")
	case version < 1 || version > schemaVersion:
		return fmt.Errorf("unsupported Yak SQLite schema version %d (expected %d)", version, schemaVersion)
	}
	var epoch string
	var recordVersion int
	if err := tx.QueryRowContext(ctx, `SELECT history_epoch, (SELECT COALESCE(max(version),0) FROM schema_migrations)
		FROM server_state WHERE singleton=1`).Scan(&epoch, &recordVersion); err != nil {
		return fmt.Errorf("read stored schema: %w", err)
	}
	if version == 1 {
		if recordVersion != 7 {
			return fmt.Errorf("unsupported Yak record schema version %d for SQLite v1", recordVersion)
		}
		if _, err := tx.ExecContext(ctx, agentInviteSQL); err != nil {
			return fmt.Errorf("upgrade schema for agent invites: %w", err)
		}
		version, recordVersion = 2, 8
	}
	if version == 2 {
		if recordVersion != 8 {
			return fmt.Errorf("unsupported Yak record schema version %d for SQLite v2", recordVersion)
		}
		if _, err := tx.ExecContext(ctx, knowledgeLinksSQL); err != nil {
			return fmt.Errorf("upgrade schema for knowledge links: %w", err)
		}
		version, recordVersion = 3, 9
	}
	if version == 3 {
		if recordVersion != 9 {
			return fmt.Errorf("unsupported Yak record schema version %d for SQLite v3", recordVersion)
		}
		if _, err := tx.ExecContext(ctx, replyInboxSQL); err != nil {
			return fmt.Errorf("upgrade schema for reply inbox items: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version=4"); err != nil {
			return err
		}
		version, recordVersion = 4, 10
	}
	if version == 4 {
		if recordVersion != 10 {
			return fmt.Errorf("unsupported Yak record schema version %d for SQLite v4", recordVersion)
		}
		if _, err := tx.ExecContext(ctx, boardLinksSQL); err != nil {
			return fmt.Errorf("upgrade board links: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "PRAGMA user_version=5"); err != nil {
			return err
		}
		recordVersion = 11
	}
	if want := postgres.RequiredVersion(); recordVersion != want {
		return fmt.Errorf("unsupported Yak record schema version %d (expected %d)", recordVersion, want)
	}
	if epoch == "" {
		return errors.New("empty history epoch")
	}
	return tx.Commit()
}

func (p *Pool) Close() {
	p.reader.Close()
	p.writer.Close()
}

func (p *Pool) Ping(ctx context.Context) error { return p.reader.PingContext(ctx) }

func (p *Pool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.BeginTx(ctx, pgx.TxOptions{})
}

func (p *Pool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if opts.BeginQuery != "" || opts.CommitQuery != "" || opts.DeferrableMode != "" {
		return nil, errors.New("unsupported SQLite transaction options")
	}
	db := p.writer
	if opts.AccessMode == pgx.ReadOnly {
		db = p.reader
	}
	t, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: opts.AccessMode == pgx.ReadOnly})
	if err != nil {
		return nil, translateError(err)
	}
	return &transaction{queries: queries{t, t}, tx: t}, nil
}

// Yak uses the query, commit and rollback operations of a pgx transaction.
// Keep PostgreSQL's wire-level features off the local query path.
type nativeFeatures struct{ pgx.Tx }

type transaction struct {
	nativeFeatures
	queries
	tx *sql.Tx
}

func (t *transaction) Begin(context.Context) (pgx.Tx, error) {
	return nil, errors.New("nested SQLite transactions are unsupported")
}

func (t *transaction) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		t.tx.Rollback()
		return err
	}
	return translateError(t.tx.Commit())
}

func (t *transaction) Rollback(context.Context) error { return translateError(t.tx.Rollback()) }
