package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	driver "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type runner interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type queries struct{ read, write runner }

func verb(query string) string {
	for word := range strings.FieldsSeq(query) {
		return strings.ToUpper(word)
	}
	return ""
}

func (q queries) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	args, err := bind(args)
	if err != nil {
		return nil, err
	}
	query = sqliteSQL(query)
	handle := q.write
	if verb(query) == "SELECT" {
		handle = q.read
	}
	r, err := handle.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, translateError(err)
	}
	return &rows{rows: r}, nil
}

type row struct {
	rows pgx.Rows
	err  error
}

func (r row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

func (q queries) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	r, err := q.Query(ctx, query, args...)
	return row{r, err}
}

func (q queries) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	args, err := bind(args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	query = sqliteSQL(query)
	r, err := q.write.ExecContext(ctx, query, args...)
	if err != nil {
		return pgconn.CommandTag{}, translateError(err)
	}
	cmd := verb(query)
	switch cmd {
	case "INSERT", "UPDATE", "DELETE":
		n, err := r.RowsAffected()
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		if cmd == "INSERT" {
			cmd += " 0"
		}
		cmd += " " + strconv.FormatInt(n, 10)
	}
	return pgconn.NewCommandTag(cmd), nil
}

// Encode JSON explicitly and preserve the difference between a NULL credential
// ceiling (all boards) and an empty one (no boards). Blobs stay binary.
func bind(args []any) ([]any, error) {
	bound := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case time.Time:
			bound[i] = v.UTC().Format(timeLayout)
		case *time.Time:
			if v != nil {
				bound[i] = v.UTC().Format(timeLayout)
			}
		case json.RawMessage:
			if v != nil {
				bound[i] = string(v)
			}
		case []byte:
			if v != nil {
				bound[i] = v
			}
		default:
			r := reflect.ValueOf(a)
			if r.Kind() == reflect.Map || r.Kind() == reflect.Slice {
				if !r.IsNil() {
					b, err := json.Marshal(a)
					if err != nil {
						return nil, err
					}
					bound[i] = string(b)
				}
			} else {
				bound[i] = a
			}
		}
	}
	return bound, nil
}

const timeLayout = "2006-01-02T15:04:05.000000000Z"

type rows struct {
	pgx.Rows // Wire-protocol methods are unused by the domain.
	rows     *sql.Rows
	err      error
}

func (r *rows) Next() bool { return r.rows.Next() }
func (r *rows) Close() {
	if err := r.rows.Close(); r.err == nil {
		r.err = translateError(err)
	}
}
func (r *rows) Err() error {
	if r.err != nil {
		return r.err
	}
	return translateError(r.rows.Err())
}

func (r *rows) Scan(dest ...any) error {
	// Leave scalar conversions (including nullable scalar pointers) to
	// database/sql. Only timestamps and JSON collections need local codecs.
	bound := make([]any, len(dest))
	for i, d := range dest {
		switch d.(type) {
		case nil:
			bound[i] = new(any) // pgx permits a nil destination to skip a column
		case *time.Time, **time.Time:
			bound[i] = timeScanner{d}
		case *[]byte:
			bound[i] = d
		default:
			p := reflect.ValueOf(d)
			if p.Kind() == reflect.Pointer && !p.IsNil() && (p.Elem().Kind() == reflect.Map || p.Elem().Kind() == reflect.Slice) {
				bound[i] = jsonScanner{p}
			} else {
				bound[i] = d
			}
		}
	}
	if err := r.rows.Scan(bound...); err != nil {
		r.err = translateError(err)
		r.Close()
		return r.err
	}
	return nil
}

type timeScanner struct{ dest any }

func (s timeScanner) Scan(src any) error {
	if p, ok := s.dest.(**time.Time); ok && src == nil {
		*p = nil
		return nil
	}
	raw, ok := src.(string)
	if !ok {
		return fmt.Errorf("cannot scan SQLite %T as a timestamp", src)
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return err
	}
	switch p := s.dest.(type) {
	case *time.Time:
		*p = t
	case **time.Time:
		*p = &t
	}
	return nil
}

type jsonScanner struct{ dest reflect.Value }

func (s jsonScanner) Scan(src any) error {
	s.dest.Elem().SetZero()
	switch v := src.(type) {
	case nil:
		return nil
	case string:
		return json.Unmarshal([]byte(v), s.dest.Interface())
	case []byte:
		return json.Unmarshal(v, s.dest.Interface())
	default:
		return fmt.Errorf("cannot scan SQLite %T as JSON", src)
	}
}

// Domain code recognizes pgx's missing-row and integrity errors. Translate
// their SQLite equivalents in one place until the remaining native queries
// move onto the storage interfaces.
func translateError(err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return pgx.ErrTxClosed
	}
	var se *driver.Error
	if !errors.As(err, &se) {
		return err
	}
	var state string
	switch se.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_ROWID:
		state = "23505"
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		state = "23503"
	case sqlite3.SQLITE_CONSTRAINT_CHECK:
		state = "23514"
	case sqlite3.SQLITE_CONSTRAINT_NOTNULL:
		state = "23502"
	default:
		return err
	}
	return &pgconn.PgError{Code: state, Message: se.Error()}
}
