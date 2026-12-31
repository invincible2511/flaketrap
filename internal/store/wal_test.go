package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type logTest struct {
	*testing.T
	s    *Store
	path string
}

func newLogTest(t *testing.T) *logTest {
	t.Helper()
	path := filepath.Join(t.TempDir(), "f.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	l := &logTest{t, s, path}
	if _, err := s.exec(t.Context(), `CREATE TABLE x (a TEXT)`); err != nil {
		t.Fatal(err)
	}
	return l
}

// write adds megabytes to the log.
func (l *logTest) write(n int) {
	l.Helper()
	for range n {
		if _, err := l.s.exec(l.Context(), `INSERT INTO x VALUES (?)`, strings.Repeat("a", 1<<20)); err != nil {
			l.Fatal(err)
		}
	}
}

func (l *logTest) size() int64 {
	l.Helper()
	fi, err := os.Stat(l.path + "-wal")
	if err != nil {
		l.Fatal(err)
	}
	return fi.Size()
}

func TestWriteAheadLogShrinks(t *testing.T) {
	l := newLogTest(t)
	l.write(1)
	rows, err := l.s.db.QueryContext(t.Context(), `SELECT a FROM x`)
	if err != nil || !rows.Next() {
		t.Fatal(err)
	}
	l.write(40)
	if l.size() < 2*maxIdleLog {
		t.Fatalf("the log has %d bytes, too few for this test", l.size())
	}
	rows.Close()
	for end := time.Now().Add(10 * time.Second); l.size() > maxIdleLog; time.Sleep(2 * tidyPause) {
		if time.Now().After(end) {
			t.Fatalf("the log keeps %d bytes, want at most %d", l.size(), maxIdleLog)
		}
		l.write(1)
	}
}

// Uploads that never pause, and people who always read, must not let the log
// grow without end.
func TestWriteAheadLogStartsAgainWhileBusy(t *testing.T) {
	for _, readers := range []int{0, 4} {
		t.Run(fmt.Sprintf("%d readers", readers), func(t *testing.T) {
			l := newLogTest(t)
			l.write(1)
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			defer wg.Wait()
			defer cancel()
			for i := range readers {
				wg.Go(func() {
					time.Sleep(time.Duration(i) * 50 * time.Millisecond)
					for ctx.Err() == nil {
						rows, err := l.s.db.QueryContext(ctx, `SELECT a FROM x`)
						if err != nil {
							continue
						}
						rows.Next()
						time.Sleep(200 * time.Millisecond)
						rows.Close()
					}
				})
			}
			for before, written := l.size(), 0; ; written++ {
				l.write(1)
				now := l.size()
				if now < before {
					t.Logf("the log had %d MB when it started again", before>>20)
					return
				}
				if before = now; written == 1500 {
					t.Fatalf("the log has %d MB and still grows", now>>20)
				}
			}
		})
	}
}

func TestCloseWaitsForTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.db")
	for range 20 {
		s, err := Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(t.Context(), `CREATE TABLE IF NOT EXISTS x (a TEXT)`); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path + "-wal"); !os.IsNotExist(err) {
			t.Fatalf("the log is still there after closing: %v", err)
		}
	}
}
