// Package store is the panel's SQLite persistence layer.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned on unique constraint violations.
var ErrConflict = errors.New("already exists")

// DBTX is satisfied by *sql.DB and *sql.Tx.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Store owns the database handle.
type Store struct {
	DB *Database
}

// Database routes context-aware queries to the request's transaction. Asking the
// single-connection pool for a second connection here would wait for ourselves.
type Database struct{ *sql.DB }

func (db *Database) Transaction(ctx context.Context) (DBTX, bool) {
	q, ok := ctx.Value(db).(DBTX)
	return q, ok
}

func (db *Database) conn(ctx context.Context) DBTX {
	if q, ok := db.Transaction(ctx); ok {
		return q
	}
	return db.DB
}

func (db *Database) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := db.conn(ctx).ExecContext(ctx, query, args...)
	return res, writeErr(err)
}

func (db *Database) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return db.conn(ctx).QueryContext(ctx, query, args...)
}

func (db *Database) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return db.conn(ctx).QueryRowContext(ctx, query, args...)
}

// SQLiteURI keeps filename characters such as #, % and ? out of URI syntax.
func SQLiteURI(path string) string {
	return "file:" + (&url.URL{Path: filepath.ToSlash(filepath.Clean(path))}).EscapedPath()
}

// Open opens (creating if needed) the SQLite database and applies migrations.
// Use ":memory:" for tests.
func Open(ctx context.Context, path string) (*Store, error) {
	dsn := SQLiteURI(path)
	if path == ":memory:" {
		dsn = "file::memory:"
	} else {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			// Old unescaped URIs may have written a different database. Never guess which one to migrate.
			legacy, _, _ := strings.Cut(path, "#")
			legacy, _, _ = strings.Cut(legacy, "?")
			if decoded, err := url.PathUnescape(legacy); err == nil {
				legacy = decoded
			}
			if legacy != path {
				if info, err := os.Stat(legacy); err == nil && info.Mode().IsRegular() {
					return nil, fmt.Errorf("database %q missing, check legacy database %q before starting", path, legacy)
				}
			}
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	dsn += "?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite has a single writer anyway, and this keeps :memory: databases shared.
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if path != ":memory:" {
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			_ = os.Chmod(p, 0o600)
		}
	}
	goose.SetBaseFS(migrations)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		db.Close()
		return nil, err
	}
	if err := goose.UpContext(ctx, db, "migrations"); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	st := &Store{DB: &Database{db}}
	if err := st.ClearExpiredHandoff(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return st, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.DB.Close() }

// TxContext also binds the transaction to calls made by fn through this Store's DB.
func (s *Store) TxContext(ctx context.Context, fn func(context.Context, DBTX) error) error {
	return s.Tx(ctx, func(q DBTX) error {
		return fn(context.WithValue(ctx, s.DB, q), q)
	})
}

// Tx runs fn in a transaction, committing when it returns nil.
func (s *Store) Tx(ctx context.Context, fn func(q DBTX) error) error {
	if _, ok := s.DB.Transaction(ctx); ok {
		return errors.New("cannot start a nested transaction")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return writeErr(err)
	}
	return tx.Commit()
}

func writeErr(err error) error {
	if err != nil && strings.Contains(err.Error(), ErrWritesPaused.Error()) {
		return ErrWritesPaused
	}
	return err
}

// mapErr converts driver errors into package errors.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case strings.Contains(err.Error(), "UNIQUE constraint failed"):
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return writeErr(err)
}

// Now is the clock used for created_at/updated_at; tests may replace it.
var Now = func() time.Time { return time.Now() }

func unix() int64 { return Now().Unix() }

// JSON helpers for TEXT columns.

func toJSON(v any) string {
	if v == nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain maps/slices are stored
	}
	return string(b)
}

func fromJSONMap(s string) (map[string]any, error) {
	m := map[string]any{}
	if s == "" {
		return m, nil
	}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	return m, nil
}

func nullInt(p *int64) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *p, Valid: true}
}

func ptrInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func nullStr(p *string) sql.NullString {
	if p == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *p, Valid: true}
}

func ptrStr(n sql.NullString) *string {
	if !n.Valid {
		return nil
	}
	v := n.String
	return &v
}
