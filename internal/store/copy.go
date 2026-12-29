package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// copyTables lists the tables that Copy fills, each after the tables it refers
// to. background_jobs is left out: a server that starts does that work
// anyway, and leaving it out lets a server run on the new database already.
var copyTables = []string{
	"repos", "suites", "runs", "tests", "results", "failures", "test_status", "quarantine",
	"failure_samples", "known_failures", "audit_events", "tokens", "sessions", "notifications_sent",
	"pending_runs", "over_limit_suites", "cost_days",
}

// Copy copies the SQLite file from into the PostgreSQL database to, which
// must not hold any data yet. It copies everything or nothing. done is
// called after each table.
//
// It upgrades the schema of the file if necessary and keeps other programs
// from writing to it while it runs.
func Copy(ctx context.Context, from, to string, done func(table string, rows int64)) error {
	if err := checkCopySource(ctx, from); err != nil {
		return err
	}
	src, err := Open(ctx, from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := Open(ctx, to)
	if err != nil {
		return err
	}
	defer dst.Close()

	copied := false
	err = src.tx(ctx, func(in *transaction) error {
		conn, err := dst.db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("store: copy: %w", err)
		}
		defer conn.Close()
		err = conn.Raw(func(c any) error {
			return pgx.BeginFunc(ctx, c.(*stdlib.Conn).Conn(), func(out pgx.Tx) error {
				if err := prepareCopy(ctx, out); err != nil {
					return err
				}
				for _, table := range copyTables {
					n, err := copyTable(ctx, in, out, table)
					if err != nil {
						return fmt.Errorf("store: copy %s: %w", table, err)
					}
					done(table, n)
				}
				if _, err := out.Exec(ctx, `ANALYZE `+strings.Join(copyTables, ", ")); err != nil {
					return fmt.Errorf("store: analyze: %w", err)
				}
				return nil
			})
		})
		copied = err == nil
		return err
	})
	if copied {
		// Only the end of the reading transaction can have failed.
		return nil
	}
	return err
}

// checkCopySource keeps Open from creating the file, or from adding tables
// to the database of another program.
func checkCopySource(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	db, err := openSQLite(path)
	if err != nil {
		return fmt.Errorf("store: open %s: %w", path, err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name IN ('schema_migrations', 'runs', 'test_status')`).Scan(&n); err != nil {
		return fmt.Errorf("store: open %s: %w", path, err)
	}
	if n != 3 {
		return fmt.Errorf("store: %s is not a flaketrap database", path)
	}
	return nil
}

func prepareCopy(ctx context.Context, out pgx.Tx) error {
	if _, err := out.Exec(ctx, `SET LOCAL statement_timeout = 0`); err != nil {
		return fmt.Errorf("store: copy: %w", err)
	}
	// A server may already run on the target. Its uploads wait until the
	// copy is done.
	if _, err := out.Exec(ctx, `LOCK TABLE `+strings.Join(copyTables, ", ")+` IN EXCLUSIVE MODE`); err != nil {
		return fmt.Errorf("store: copy: %w", err)
	}
	for _, table := range copyTables {
		var some bool
		if err := out.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+`)`).Scan(&some); err != nil {
			return fmt.Errorf("store: copy: %w", err)
		}
		if some {
			return fmt.Errorf("store: the PostgreSQL database already has data (in %s); copy into an empty one", table)
		}
	}
	return nil
}

func copyTable(ctx context.Context, in *transaction, out pgx.Tx, table string) (int64, error) {
	var want int64
	if err := in.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&want); err != nil {
		return 0, err
	}
	rows, err := in.QueryContext(ctx, `SELECT * FROM `+table)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	if _, err := out.CopyFrom(ctx, pgx.Identifier{table}, columns, &copyRows{rows: rows, columns: columns}); err != nil {
		return 0, err
	}
	var got int64
	if err := out.QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&got); err != nil {
		return 0, err
	}
	if got != want {
		return 0, fmt.Errorf("%d rows arrived, want %d", got, want)
	}
	if columns[0] == "id" && got > 0 {
		if _, err := out.Exec(ctx, `SELECT setval(pg_get_serial_sequence('`+table+`', 'id'), (SELECT MAX(id) FROM `+table+`))`); err != nil {
			return 0, fmt.Errorf("set the next id: %w", err)
		}
	}
	return got, nil
}

// copyRows feeds rows of SQLite to COPY.
type copyRows struct {
	rows    *sql.Rows
	columns []string
}

func (c *copyRows) Next() bool { return c.rows.Next() }
func (c *copyRows) Err() error { return c.rows.Err() }

func (c *copyRows) Values() ([]any, error) {
	values, into := make([]any, len(c.columns)), make([]any, len(c.columns))
	for i := range values {
		into[i] = &values[i]
	}
	if err := c.rows.Scan(into...); err != nil {
		return nil, err
	}
	for i, name := range c.columns {
		switch name {
		case "infra_excluded", "cancelled", "red", "muted", "lost_estimated":
			if n, ok := values[i].(int64); ok {
				values[i] = n != 0
			}
		}
	}
	return storable(values), nil
}
