package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

func openAt(t *testing.T, db string) *Store {
	t.Helper()
	s, err := Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// must fails the test on an error of a call whose result does not matter.
func must[T any](t *testing.T) func(T, error) {
	return func(_ T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func noProgress(string, int64) {}

// dump returns every row of a table as text, the same on both databases.
func dump(t *testing.T, s *Store, table string) []string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), `SELECT * FROM `+table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		values, err := (&copyRows{rows: rows, columns: columns}).Values()
		if err != nil {
			t.Fatal(err)
		}
		var cells []string
		for i, v := range values {
			cells = append(cells, fmt.Sprintf("%s=%v", columns[i], v))
		}
		slices.Sort(cells) // the databases order columns differently
		out = append(out, strings.Join(cells, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestCopyKnowsEveryTable(t *testing.T) {
	s := openAt(t, filepath.Join(t.TempDir(), "ft.db"))
	rows, err := s.db.QueryContext(context.Background(), `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := append([]string{"background_jobs", "schema_migrations"}, copyTables...)
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("tables = %v, want %v", got, want)
	}
}

func TestCopy(t *testing.T) {
	to, ctx := testdb.Postgres(t), context.Background()
	from := filepath.Join(t.TempDir(), "ft.db")
	src := openAt(t, from)

	for i := range 12 {
		out, failed := junit.Passed, 0
		if i%2 == 1 {
			out, failed = junit.Failed, 1
		}
		r := run(i, fmt.Sprintf("s%d", i/2))
		r.Cancelled = i == 0
		if i == 1 {
			r.CommitTime, r.CIJob = t0, "odd\x00\xff"
		}
		flaky := res("flaky", out, 1, failed, "boom\x00")
		flaky.DurationMS = 1500
		linux := res("ok", junit.Passed, 1, 0, "")
		linux.Variant = "linux"
		must[IngestResult](t)(src.Ingest(ctx, r, []junit.Result{flaky, linux, res("skipped", junit.Skipped, 1, 0, "")}))
	}
	must[int](t)(src.Rescore(ctx, t0.Add(13*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})))
	must[IngestResult](t)(src.Ingest(ctx, run(12, "s12"), []junit.Result{res("ok", junit.Passed, 1, 0, "")}))
	if err := src.Quarantine(ctx, QuarantineRequest{TestRef: TestRef{Suite: "api", Key: "c::flaky"}, Reason: "why", Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	secret, token, err := src.CreateToken(ctx, "ci", ScopeIngest, "o/r", t0)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := src.CreateSession(ctx, token.ID, t0, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := src.MarkSent(ctx, "slack", []string{"event"}, t0); err != nil {
		t.Fatal(err)
	}
	must[any](t)(src.db.Exec(`INSERT INTO over_limit_suites SELECT id FROM suites`))

	progress := map[string]int64{}
	if err := Copy(ctx, from, to, func(table string, n int64) { progress[table] = n }); err != nil {
		t.Fatal(err)
	}

	dst := openAt(t, to)
	for _, table := range copyTables {
		want, got := dump(t, src, table), dump(t, dst, table)
		if len(want) == 0 {
			t.Errorf("%s is empty, so its copy is not tested", table)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %q\nwant %q", table, got, want)
		}
		if progress[table] != int64(len(want)) {
			t.Errorf("reported %d rows of %s, want %d", progress[table], table, len(want))
		}
	}

	must[Token](t)(dst.VerifyToken(ctx, secret, t0))
	must[Token](t)(dst.VerifySession(ctx, cookie, t0))
	// New rows get ids after the copied ones, in every table that has them.
	r := run(13, "s13")
	r.Repo, r.Suite = "o/new", "new"
	must[IngestResult](t)(dst.Ingest(ctx, r, []junit.Result{res("new", junit.Failed, 1, 1, "x")}))
	if err := dst.Quarantine(ctx, QuarantineRequest{TestRef: TestRef{Suite: "new", Key: "c::new"}}, t0); err != nil {
		t.Error(err)
	}
	if _, _, err := dst.CreateToken(ctx, "new", ScopeRead, "", t0); err != nil {
		t.Error(err)
	}

	if err := Copy(ctx, from, to, noProgress); err == nil || !strings.Contains(err.Error(), "already has data") {
		t.Errorf("second copy: %v", err)
	}
}

func TestCopyIsAllOrNothing(t *testing.T) {
	to, ctx := testdb.Postgres(t), context.Background()
	from := filepath.Join(t.TempDir(), "ft.db")
	src := openAt(t, from)
	must[IngestResult](t)(src.Ingest(ctx, run(1, "s"), []junit.Result{res("a", junit.Passed, 1, 0, "")}))
	// Different in SQLite, the same once PostgreSQL can store them.
	must[any](t)(src.db.Exec(`INSERT INTO notifications_sent (sink, id, sent_at) VALUES ('s', ?, 1), ('s', ?, 1)`, "a\x00", "a\uFFFD"))
	if err := Copy(ctx, from, to, noProgress); err == nil || !strings.Contains(err.Error(), "copy notifications_sent") {
		t.Fatalf("err = %v", err)
	}
	dst := openAt(t, to)
	for _, table := range copyTables {
		if n := count(t, dst, table); n != 0 {
			t.Errorf("%s has %d rows after a failed copy", table, n)
		}
	}
	must[any](t)(src.db.Exec(`DELETE FROM notifications_sent`))
	if err := Copy(ctx, from, to, noProgress); err != nil {
		t.Errorf("copy after a failed one: %v", err)
	}
}

func TestCopyRefusesOtherFiles(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	if err := Copy(ctx, missing, "postgres://127.0.0.1:1/d", noProgress); err == nil {
		t.Error("a missing file was accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("the missing file was created: %v", err)
	}
	other := filepath.Join(dir, "other.db")
	db, err := openSQLite(other)
	if err != nil {
		t.Fatal(err)
	}
	must[any](t)(db.Exec(`CREATE TABLE mine (x INTEGER)`))
	db.Close()
	if err := Copy(ctx, other, "postgres://127.0.0.1:1/d", noProgress); err == nil || !strings.Contains(err.Error(), "not a flaketrap database") {
		t.Errorf("other program's file: %v", err)
	}
}
