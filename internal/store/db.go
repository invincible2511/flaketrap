package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"modernc.org/sqlite" // also registers the pure-Go "sqlite" driver
	sqlite3 "modernc.org/sqlite/lib"
)

// IsPostgres reports whether a -db value is a PostgreSQL URL rather than the
// path of a SQLite file.
func IsPostgres(db string) bool {
	return strings.HasPrefix(db, "postgres://") || strings.HasPrefix(db, "postgresql://")
}

// misspelled reports whether db is meant for PostgreSQL but not a URL that
// this package takes. As a file name it would end up in logs, password
// included.
func misspelled(db string) bool {
	l := strings.ToLower(db)
	return !IsPostgres(db) && (strings.HasPrefix(l, "postgres:") || strings.HasPrefix(l, "postgresql:") ||
		strings.Contains(l, "password=") || strings.Contains(l, "host="))
}

// ambiguous reports whether a PostgreSQL URL has an "@" after the host. It
// then is probably part of a password with an unescaped "/", "?" or "#", of
// which a parser takes a piece for the database name.
func ambiguous(dsn string) bool {
	_, rest, _ := strings.Cut(dsn, "://")
	i := strings.IndexAny(rest, "/?#")
	return i >= 0 && strings.Contains(rest[i:], "@")
}

// Redact returns a -db value that is safe to log: a PostgreSQL URL without
// its password and parameters.
func Redact(db string) string {
	if misspelled(db) {
		return "(not a postgres:// URL)"
	}
	if !IsPostgres(db) {
		return db
	}
	u, err := url.Parse(db)
	if err != nil || ambiguous(db) {
		return "postgres://(not a valid URL)"
	}
	safe := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	if name := u.User.Username(); name != "" {
		safe.User = url.User(name)
	}
	return safe.String()
}

// database runs the queries of this package, which are written with "?"
// placeholders and no literal question marks, on either database.
type database struct {
	*sql.DB
	postgres bool
}

func (d *database) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	query, args = adapt(d.postgres, query, args)
	return d.DB.QueryContext(ctx, query, args...)
}

func (d *database) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	query, args = adapt(d.postgres, query, args)
	return d.DB.QueryRowContext(ctx, query, args...)
}

func (d *database) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	query, args = adapt(d.postgres, query, args)
	return d.DB.ExecContext(ctx, query, args...)
}

type transaction struct {
	*sql.Tx
	postgres bool
}

func (t *transaction) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	query, args = adapt(t.postgres, query, args)
	return t.Tx.QueryContext(ctx, query, args...)
}

func (t *transaction) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	query, args = adapt(t.postgres, query, args)
	return t.Tx.QueryRowContext(ctx, query, args...)
}

func (t *transaction) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	query, args = adapt(t.postgres, query, args)
	return t.Tx.ExecContext(ctx, query, args...)
}

func adapt(postgres bool, query string, args []any) (string, []any) {
	if !postgres {
		return query, args
	}
	return numbered(query), storable(args)
}

// numbered turns "?" placeholders into the $1, $2, ... of PostgreSQL.
func numbered(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}
	var b strings.Builder
	n := 0
	for {
		i := strings.IndexByte(query, '?')
		if i < 0 {
			b.WriteString(query)
			return b.String()
		}
		n++
		b.WriteString(query[:i])
		b.WriteByte('$')
		b.WriteString(strconv.Itoa(n))
		query = query[i+1:]
	}
}

// anyOf returns the condition "is one of values" and its arguments. For
// PostgreSQL it is one array argument, so that lists of different lengths
// share one prepared statement.
func anyOf[T any](postgres bool, values []T) (string, []any) {
	if postgres {
		return "= ANY(?)", []any{values}
	}
	args := make([]any, len(values))
	for i, v := range values {
		args[i] = v
	}
	return "IN (?" + strings.Repeat(", ?", len(values)-1) + ")", args
}

// among is like anyOf for any number of ids. SQLite limits the number of
// arguments, so there it is one with JSON.
func among(postgres bool, ids []int64) (string, any, error) {
	if postgres {
		return "= ANY(?)", ids, nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return "", nil, fmt.Errorf("store: list of ids: %w", err)
	}
	return "IN (SELECT value FROM json_each(?))", string(list), nil
}

// storable replaces what a PostgreSQL text value cannot hold: NUL and
// invalid UTF-8. SQLite takes both. Doing it for every query means a name
// is still found by the value it came in with.
func storable(args []any) []any {
	var out []any
	for i, a := range args {
		var clean any
		switch v := a.(type) {
		case string:
			if c := storableText(v); c != v {
				clean = c
			}
		case []string:
			for j, s := range v {
				if c := storableText(s); c != s {
					if clean == nil {
						clean = append([]string(nil), v...)
					}
					clean.([]string)[j] = c
				}
			}
		}
		if clean != nil {
			if out == nil {
				out = append([]any(nil), args...)
			}
			out[i] = clean
		}
	}
	if out == nil {
		return args
	}
	return out
}

func storableText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD")
}

func openSQLite(path string) (*sql.DB, error) {
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	q.Add("_pragma", "synchronous(NORMAL)")
	// The write-ahead log grows while something reads for a long time, and
	// SQLite keeps the file at its largest size unless told otherwise.
	q.Add("_pragma", fmt.Sprintf("journal_size_limit(%d)", maxIdleLog))
	// Otherwise SQLite tidies the log at the end of almost every upload.
	q.Add("_pragma", fmt.Sprintf("wal_autocheckpoint(%d)", autoCheckpoint))
	// A deferred transaction that reads before it writes gets SQLITE_BUSY
	// at once when another writer holds the lock, without waiting for
	// busy_timeout. Taking the write lock up front makes it wait.
	q.Add("_txlock", "immediate")
	return sql.Open("sqlite", path+"?"+q.Encode())
}

func openPostgres(dsn string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || ambiguous(dsn) {
		// Not wrapped: the parser quotes the part it stumbled over, which
		// can be a piece of the password.
		return nil, errors.New("the PostgreSQL URL is not valid; special characters such as @, / and # must be percent-encoded in the password and parameters")
	}
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	if cfg.RuntimeParams["application_name"] == "" {
		cfg.RuntimeParams["application_name"] = "flaketrap"
	}
	db := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, keepalives)
		return err
	}))
	db.SetMaxOpenConns(maxPostgresConns)
	db.SetMaxIdleConns(maxPostgresConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	// Lets a server that moved to another address be found again.
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

// keepalives makes PostgreSQL notice within a minute that the machine at the
// other end is gone, and release its locks. Its default is two hours. They
// are set after connecting because PgBouncer refuses them as parameters.
const keepalives = `SELECT set_config('tcp_keepalives_idle', '30', false),
	set_config('tcp_keepalives_interval', '10', false),
	set_config('tcp_keepalives_count', '3', false)`

// maxPostgresConns bounds the connections of one process; PostgreSQL allows
// 100 in all by default.
const maxPostgresConns = 10

// minPostgres is the oldest supported PostgreSQL major version.
const minPostgres = 15

func checkPostgres(ctx context.Context, tx *transaction) error {
	var (
		version  int
		encoding string
	)
	if err := tx.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int, current_setting('server_encoding')`).
		Scan(&version, &encoding); err != nil {
		return fmt.Errorf("check server version: %w", err)
	}
	if version/10000 < minPostgres {
		return fmt.Errorf("PostgreSQL %d is too old; use %d or later", version/10000, minPostgres)
	}
	if encoding != "UTF8" {
		return fmt.Errorf("the database uses the %s encoding; create it with ENCODING 'UTF8'", encoding)
	}
	return nil
}

// PostgreSQL error codes.
const (
	pgSerializationFailure = "40001"
	pgDeadlock             = "40P01"
	pgLockNotAvailable     = "55P03"
	pgAdminShutdown        = "57P01"
	pgCrashShutdown        = "57P02"
	pgCannotConnectNow     = "57P03"
)

// retryable reports whether PostgreSQL ended a transaction only because of
// another one, so that running it again is the right answer.
func retryable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == pgSerializationFailure || pe.Code == pgDeadlock)
}

// IsBusy reports whether err means that the database cannot answer right
// now, so that trying again later makes sense: another process kept SQLite
// locked, or PostgreSQL is restarting, unreachable or out of connections. A
// transaction that lost its connection may have been committed, so what is
// tried again has to be safe to repeat.
func IsBusy(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		return se.Code()&0xff == sqlite3.SQLITE_BUSY
	}
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) {
		return true
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case pgSerializationFailure, pgDeadlock, pgLockNotAvailable, pgAdminShutdown, pgCrashShutdown, pgCannotConnectNow:
			return true
		}
		// Connection exceptions and insufficient resources.
		return strings.HasPrefix(pe.Code, "08") || strings.HasPrefix(pe.Code, "53")
	}
	if pgconn.SafeToRetry(err) {
		return true
	}
	// Giving up on a query closes its connection too.
	if errors.Is(err, context.Canceled) {
		return false
	}
	var ne *net.OpError
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne)
}
