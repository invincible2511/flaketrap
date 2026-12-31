package store

import (
	"context"
	"fmt"
	"time"
)

// SQLite writes changes to a log first and copies them to the database later.
// By default it copies at the end of a transaction, which took almost half
// the time of an upload. tidyLog does it next to the uploads instead.
const (
	// maxIdleLog is the size in bytes that the log shrinks to when SQLite
	// starts it again.
	maxIdleLog = 16 << 20
	// maxBusyLog is the size in pages of 4 KB at which uploads wait for a
	// moment, because SQLite only starts the log again when all is copied.
	maxBusyLog = 64 << 20 / 4096
	// autoCheckpoint is the size in pages at which SQLite copies by itself,
	// in case tidyLog does not get to it.
	autoCheckpoint = 4 * maxBusyLog
	// tidyPause lets changes collect. A page that changed several times is
	// copied once.
	tidyPause = 250 * time.Millisecond
	// restartWait is how long uploads wait at most for those who still read
	// from the log.
	restartWait = 500 * time.Millisecond
	busyTimeout = 5 * time.Second
)

func (s *Store) tidyLog(ctx context.Context) {
	limit := maxBusyLog
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wrote:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(tidyPause):
		}
		pages := s.checkpoint(ctx)
		if pages < maxBusyLog {
			limit = maxBusyLog
		}
		if pages < limit || s.lockWriter(ctx) != nil {
			continue
		}
		s.restartLog(ctx)
		<-s.writer
		// Somebody who reads for long prevents it. Then uploads must not wait
		// each time for nothing.
		limit = 2 * pages
	}
}

// checkpoint copies what it can without waiting for anybody, and returns the
// size of the log in pages. An error needs no care: the changes are safe in
// the log, and the next write tries again.
func (s *Store) checkpoint(ctx context.Context) (pages int) {
	var busy, copied int
	_ = s.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &pages, &copied)
	return pages
}

// restartLog copies the little that is left, and waits until nobody reads from
// the log, so that the next write starts it again. The caller is the writer.
func (s *Store) restartLog(ctx context.Context) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return
	}
	defer conn.Close()
	timeout := func(ctx context.Context, d time.Duration) error {
		_, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA busy_timeout = %d`, d.Milliseconds()))
		return err
	}
	defer func() { _ = timeout(context.WithoutCancel(ctx), busyTimeout) }()
	if timeout(ctx, restartWait) == nil {
		_, _ = conn.ExecContext(ctx, `PRAGMA wal_checkpoint(RESTART)`)
	}
}
