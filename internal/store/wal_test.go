package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAheadLogShrinks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "f.db")
	db, err := openSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	write := func(n int) {
		t.Helper()
		for range n {
			if _, err := db.ExecContext(ctx, `INSERT INTO x VALUES (?)`, strings.Repeat("a", 1<<20)); err != nil {
				t.Fatal(err)
			}
		}
	}
	size := func() int64 {
		t.Helper()
		fi, err := os.Stat(path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE x (a TEXT)`); err != nil {
		t.Fatal(err)
	}
	write(1)
	rows, err := db.QueryContext(ctx, `SELECT a FROM x`)
	if err != nil || !rows.Next() {
		t.Fatal(err)
	}
	write(40)
	if size() < 2*maxIdleLog {
		t.Fatalf("the log has %d bytes, too few for this test", size())
	}
	rows.Close()
	write(3)
	if got := size(); got > maxIdleLog {
		t.Errorf("the log keeps %d bytes, want at most %d", got, maxIdleLog)
	}
}
