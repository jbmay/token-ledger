// Package store provides a dual-dialect persistence layer supporting both
// SQLite (for local development and single-pod PVC deployments) and
// PostgreSQL (for Kubernetes production).
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Dialect identifies the active SQL backend.
type Dialect string

const (
	DialectSQLite   Dialect = "sqlite"
	DialectPostgres Dialect = "postgres"
)

var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

// Store wraps a database/sql.DB with dialect-aware query helpers.
type Store struct {
	db      *sql.DB
	dialect Dialect
}

// Open connects to either SQLite (dsn like "sqlite:///path/to.db",
// "file:...", ":memory:", or a bare filepath) or PostgreSQL
// ("postgres://..." / "postgresql://..."), runs schema migrations, and seeds
// default pricing profiles on first boot.
func Open(ctx context.Context, dsn string) (*Store, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("database DSN is required")
	}

	var (
		dialect Dialect
		driver  string
		connStr string
	)

	lower := strings.ToLower(dsn)
	switch {
	case strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://"):
		dialect = DialectPostgres
		driver = "pgx"
		connStr = dsn
	default:
		dialect = DialectSQLite
		driver = "sqlite"
		path := dsn
		path = strings.TrimPrefix(path, "sqlite://")
		if path != ":memory:" && !strings.HasPrefix(path, "file:") {
			if dir := filepath.Dir(path); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return nil, fmt.Errorf("create sqlite directory: %w", err)
				}
			}
			connStr = fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)", path)
		} else if path == ":memory:" {
			connStr = "file::memory:?cache=shared&_pragma=foreign_keys(ON)"
		} else {
			connStr = path
		}
	}

	db, err := sql.Open(driver, connStr)
	if err != nil {
		return nil, fmt.Errorf("open %s database: %w", dialect, err)
	}

	if dialect == DialectSQLite {
		// SQLite allows one writer at a time; a single pooled connection avoids SQLITE_BUSY races.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(15)
		db.SetMaxIdleConns(5)
		db.SetConnMaxLifetime(30 * time.Minute)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s database: %w", dialect, err)
	}

	s := &Store{db: db, dialect: dialect}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s database: %w", dialect, err)
	}
	if err := s.SeedDefaultPricing(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("seed default pricing: %w", err)
	}
	return s, nil
}

// Close closes the underlying DB pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Dialect returns DialectSQLite or DialectPostgres.
func (s *Store) Dialect() Dialect {
	return s.dialect
}

// Ping verifies database connectivity for /readyz.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// rebind converts ? placeholders to $1, $2, ... when targeting PostgreSQL.
func (s *Store) rebind(query string) string {
	if s.dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	argNum := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			fmt.Fprintf(&b, "$%d", argNum)
			argNum++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

// dbTime converts a Go time.Time into the appropriate driver representation.
func (s *Store) dbTime(t time.Time) any {
	u := t.UTC()
	if s.dialect == DialectPostgres {
		return u
	}
	return u.Format(time.RFC3339Nano)
}

func (s *Store) dbNullableTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return s.dbTime(*t)
}

func scanTime(raw any) (time.Time, error) {
	if raw == nil {
		return time.Time{}, nil
	}
	switch v := raw.(type) {
	case time.Time:
		return v.UTC(), nil
	case string:
		return parseDBTimeString(v)
	case []byte:
		return parseDBTimeString(string(v))
	default:
		return time.Time{}, fmt.Errorf("unsupported time scan type %T", raw)
	}
}

func parseDBTimeString(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized timestamp %q", s)
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
