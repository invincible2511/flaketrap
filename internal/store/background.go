package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Lock names background work that one server at a time does, however many
// share the database.
type Lock int

const (
	LockScore Lock = iota
	LockNotify
	LockCleanup
	lockCount
)

// lockPoll is how often a server asks for a lock that another one holds.
// Waiting inside PostgreSQL instead would run into statement_timeout.
const lockPoll = 100 * time.Millisecond

// WithLock runs fn while holding l, waiting for it if necessary. See TryLock
// for the store that fn gets.
func (s *Store) WithLock(ctx context.Context, l Lock, fn func(*Store) error) error {
	_, err := s.withLock(ctx, l, true, fn)
	return err
}

// TryLock runs fn while holding l and reports whether it did; if l is taken
// it returns at once.
//
// On PostgreSQL the lock belongs to a connection, and the store passed to fn
// writes over that connection. A server that lost the connection, and with
// it the lock, therefore cannot overwrite what the next holder writes. On
// SQLite the lock only covers this process, which has the file to itself.
func (s *Store) TryLock(ctx context.Context, l Lock, fn func(*Store) error) (bool, error) {
	return s.withLock(ctx, l, false, fn)
}

func (s *Store) withLock(ctx context.Context, l Lock, wait bool, fn func(*Store) error) (bool, error) {
	if !s.db.postgres {
		if !wait {
			select {
			case s.locks[l] <- struct{}{}:
			default:
				return false, nil
			}
		} else {
			select {
			case s.locks[l] <- struct{}{}:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		defer func() { <-s.locks[l] }()
		return true, fn(s)
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("store: lock: %w", err)
	}
	defer conn.Close()
	for {
		var got bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(`+lockKey+`)`, lockClass+int32(l)).Scan(&got); err != nil {
			// The lock may have been granted before the answer got lost.
			discard(conn)
			return false, fmt.Errorf("store: lock: %w", err)
		}
		if got {
			break
		}
		if !wait {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var ok bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock(`+lockKey+`)`, lockClass+int32(l)).Scan(&ok); err != nil || !ok {
			discard(conn)
		}
	}()
	locked := *s
	locked.conn = conn
	return true, fn(&locked)
}

// lockClass marks the advisory locks of flaketrap ("fla"). lockKey pairs it
// with the runs table, because advisory locks span all schemas of a database
// and two installations must not wait for each other.
const (
	lockClass = int32(0x666c61) << 7
	lockKey   = `$1::int, ('runs'::regclass::oid::bigint - 2147483648)::int`
)

// discard closes the connection instead of returning it to the pool, which
// makes PostgreSQL release its locks.
func discard(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

// Held returns an error when the lock this store was handed out with is lost.
func (s *Store) Held(ctx context.Context) error {
	if s.conn == nil {
		return nil
	}
	if err := s.conn.PingContext(ctx); err != nil {
		return fmt.Errorf("store: lock lost: %w", err)
	}
	return nil
}

// maxRunIDs bounds the run ids bound into one query.
const maxRunIDs = 500

// PendingRuns lists the runs whose tests have not been scored since they
// were uploaded.
func (s *Store) PendingRuns(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id FROM pending_runs ORDER BY run_id`)
	if err != nil {
		return nil, fmt.Errorf("store: pending runs: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan pending run: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AnyPending reports whether one of ids still has to be scored.
func (s *Store) AnyPending(ctx context.Context, ids ...int64) (bool, error) {
	for batch := range slices.Chunk(ids, maxRunIDs) {
		in, args := anyOf(s.db.postgres, batch)
		var pending bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pending_runs WHERE run_id `+in+`)`, args...).Scan(&pending); err != nil {
			return false, fmt.Errorf("store: pending runs: %w", err)
		}
		if pending {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) clearPending(ctx context.Context, ids []int64) error {
	for batch := range slices.Chunk(ids, maxRunIDs) {
		in, args := anyOf(s.db.postgres, batch)
		if _, err := s.exec(ctx, `DELETE FROM pending_runs WHERE run_id `+in, args...); err != nil {
			return fmt.Errorf("store: clear pending runs: %w", err)
		}
	}
	return nil
}

// Job names background work that covers the whole database.
type Job string

const (
	JobFullRescore Job = "full_rescore"
	JobCleanup     Job = "cleanup"

	// deletedBefore is not work: its time is the one before which runs may be
	// missing.
	deletedBefore Job = "deleted_before"
	// flakyCounted is when the flaky tests of all repositories were counted.
	flakyCounted Job = "flaky_counted"
)

// Now returns the time that LastRun and SetLastRun go by. On PostgreSQL it is
// that of the database, because the clocks of the servers can differ.
func (s *Store) Now(ctx context.Context) (time.Time, error) {
	if !s.db.postgres {
		return time.Now().Truncate(time.Millisecond), nil
	}
	var ms int64
	if err := s.db.QueryRowContext(ctx, `SELECT floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint`).Scan(&ms); err != nil {
		return time.Time{}, fmt.Errorf("store: time: %w", err)
	}
	return time.UnixMilli(ms), nil
}

// LastRun returns when job last ran on any server; zero if it never did.
func (s *Store) LastRun(ctx context.Context, job Job) (time.Time, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT last_at FROM background_jobs WHERE name = ?`, string(job)).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("store: last %s: %w", job, err)
	}
	return time.UnixMilli(at), nil
}

// SetLastRun records that job ran at the given time.
func (s *Store) SetLastRun(ctx context.Context, job Job, at time.Time) error {
	if _, err := s.exec(ctx, `INSERT INTO background_jobs (name, last_at) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET last_at = excluded.last_at`, string(job), at.UnixMilli()); err != nil {
		return fmt.Errorf("store: record %s: %w", job, err)
	}
	return nil
}

// OverLimitSuites lists the suites that the last AutoQuarantine left alone.
func (s *Store) OverLimitSuites(ctx context.Context) ([]SuiteRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT re.name, su.name FROM over_limit_suites o
		JOIN suites su ON su.id = o.suite_id
		JOIN repos re ON re.id = su.repo_id
		ORDER BY re.name, su.name`)
	if err != nil {
		return nil, fmt.Errorf("store: suites over the limit: %w", err)
	}
	defer rows.Close()
	var out []SuiteRef
	for rows.Next() {
		var ref SuiteRef
		if err := rows.Scan(&ref.Repo, &ref.Suite); err != nil {
			return nil, fmt.Errorf("store: scan suite over the limit: %w", err)
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}
