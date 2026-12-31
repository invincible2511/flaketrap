package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// Uploads that never pause must not let the log grow without end.
func TestWriteAheadLogStaysSmallWhileBusy(t *testing.T) {
	l := newLogTest(t)
	const limit = 4096 * maxBusyLog
	var most, written int64
	for end := time.Now().Add(20 * time.Second); written < 6*limit && time.Now().Before(end); written += 1 << 20 {
		l.write(1)
		most = max(most, l.size())
	}
	t.Logf("wrote %d MB, the log had up to %d MB", written>>20, most>>20)
	if written > 3*limit && most > 3*limit {
		t.Errorf("the log grew to %d MB", most>>20)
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
