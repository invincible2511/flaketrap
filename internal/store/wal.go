package store

import (
	"context"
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
)

func (s *Store) tidyLog(ctx context.Context) {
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
		if s.checkpoint(ctx) < maxBusyLog || s.lockWriter(ctx) != nil {
			continue
		}
		// Little is left to copy, so this is short.
		s.checkpoint(ctx)
		<-s.writer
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
