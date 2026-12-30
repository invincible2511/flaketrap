package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		"ft.db":     "ft.db",
		`C:\x\f.db`: `C:\x\f.db`,
		"postgres://u:pw@h:5432/d?sslmode=require&password=pw": "postgres://u@h:5432/d",
		"postgresql://h/d":       "postgresql://h/d",
		"postgres://u:pw/x@h/d":  "postgres://(not a valid URL)",
		"postgres://u:%zzpw@h/d": "postgres://(not a valid URL)",
		"postgres://u:12/pw@h/d": "postgres://(not a valid URL)",
		"postgres://u:12#pw@h/d": "postgres://(not a valid URL)",
		"POSTGRES://u:pw@h/d":    "(not a postgres:// URL)",
		"host=h password=pw":     "(not a postgres:// URL)",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNumbered(t *testing.T) {
	if got := numbered("a = ? AND b IN (?, ?) LIMIT ?"); got != "a = $1 AND b IN ($2, $3) LIMIT $4" {
		t.Error(got)
	}
}

func TestStorable(t *testing.T) {
	list := []string{"ok", "a\x00b"}
	in := []any{1, "fine", "bad\xff", list}
	got := storable(in)
	if got[2] != "bad\uFFFD" || got[3].([]string)[1] != "a\uFFFDb" {
		t.Errorf("got %q", got)
	}
	if in[2] != "bad\xff" || list[1] != "a\x00b" {
		t.Error("the caller's values were changed")
	}
}

func TestOpenRefusesOtherConnectionStrings(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, db := range []string{
		"host=127.0.0.1 port=1 user=u password=s3cret",
		"Postgres://u:s3cret@127.0.0.1:1/d",
		"postgres://127.0.0.1:1/s3cret@db.invalid/d",
	} {
		s, err := Open(context.Background(), db)
		if err == nil {
			s.Close()
			t.Errorf("%s was opened", db)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("the error shows the password: %v", err)
		}
	}
	if files, _ := os.ReadDir("."); len(files) != 0 {
		t.Errorf("created %v", files)
	}
}

func TestUnreachablePostgresIsBusy(t *testing.T) {
	_, err := Open(context.Background(), "postgres://u:s3cret@127.0.0.1:1/d?sslmode=disable")
	if !IsBusy(err) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("err = %v", err)
	}
}

func TestALostConnectionIsBusy(t *testing.T) {
	for _, err := range []error{
		driver.ErrBadConn,
		io.ErrUnexpectedEOF,
		&net.OpError{Op: "read", Err: syscall.ECONNRESET},
	} {
		if !IsBusy(fmt.Errorf("store: insert run: %w", err)) {
			t.Errorf("%v is not worth another try", err)
		}
	}
	for _, err := range []error{
		sql.ErrNoRows,
		errors.Join(context.Canceled, &net.OpError{Op: "read", Err: syscall.ECONNRESET}),
	} {
		if IsBusy(err) {
			t.Errorf("%v counts as busy", err)
		}
	}
}

// Otherwise a machine that disappears keeps its locks for hours.
func TestPostgresChecksThatTheServerIsAlive(t *testing.T) {
	s, err := Open(context.Background(), testdb.Postgres(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var idle, interval, count int
	if err := s.db.QueryRow(`SELECT current_setting('tcp_keepalives_idle')::int, current_setting('tcp_keepalives_interval')::int,
		current_setting('tcp_keepalives_count')::int`).Scan(&idle, &interval, &count); err != nil {
		t.Fatal(err)
	}
	if after := idle + interval*count; idle == 0 || after > 60 {
		t.Errorf("noticed after %d s (idle %d, interval %d, count %d)", after, idle, interval, count)
	}
}

func TestServersStartingTogetherMigrateOnce(t *testing.T) {
	db := testdb.Postgres(t)
	errs := make(chan error)
	for range 8 {
		go func() {
			s, err := Open(context.Background(), db)
			if err == nil {
				s.Close()
			}
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestOddTextIsStored(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := run(1, "s")
	r.Suite, r.Branch, r.CIJob = "api\x00", "feat\xff", "j\x00b"
	bad := res("a\xff", junit.Failed, 1, 1, "x\x00y")
	for range 2 {
		if _, err := s.Ingest(ctx, r, []junit.Result{bad}); err != nil {
			t.Fatal(err)
		}
		r.IdemKey = "again"
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: TestRef{Suite: r.Suite, Key: bad.Key}, Reason: "\x00"}, t0); err != nil {
		t.Errorf("the test is not found by the name it came in with: %v", err)
	}
	if n := count(t, s, "tests"); n != 1 {
		t.Errorf("%d tests, want 1", n)
	}
}

func TestLongNames(t *testing.T) {
	s, ctx := open(t), context.Background()
	long := strings.Repeat("ab\u00e9", 1000)
	r := run(1, "s")
	r.Variant = "linux"
	a, b := res("a", junit.Passed, 1, 0, ""), res("a", junit.Passed, 1, 0, "")
	a.Variant, b.Variant = long+"1", long+"2"
	if _, err := s.Ingest(ctx, r, []junit.Result{a, b}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "results"); n != 2 {
		t.Errorf("%d results, want one per variant", n)
	}
	r.Suite, r.IdemKey = long, "long"
	if _, err := s.Ingest(ctx, r, []junit.Result{a}); err == nil || len(err.Error()) > 200 {
		t.Errorf("long suite: %v", err)
	}
}

func TestListsSortByByteValue(t *testing.T) {
	s, ctx := open(t), context.Background()
	var results []junit.Result
	for _, name := range []string{"b", "A", "a", "B", "_", "\u00e9", "Z"} {
		results = append(results, res(name, junit.Failed, 1, 1, "x"))
	}
	got, err := s.Ingest(ctx, run(1, "s"), results)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := s.RunSummary(ctx, got.RunID, t0)
	if err != nil {
		t.Fatal(err)
	}
	var order string
	for _, tt := range sum.Tests {
		order += strings.TrimPrefix(tt.Key, "c::")
	}
	if order != "ABZ_ab\u00e9" {
		t.Errorf("order = %q", order)
	}
}

// Rows and values that take part in more than one batch.
func TestLargeUpload(t *testing.T) {
	s, ctx := open(t), context.Background()
	n := 100
	if s.db.postgres {
		n = 2*pgBatch + 10
	}
	for i := range 7 {
		var results []junit.Result
		for j := range n {
			r := res(fmt.Sprintf("T%05d", j), junit.Failed, 1, 1, fmt.Sprintf("m%d", i))
			if i%2 == 1 && j%2 == 0 {
				r = res(r.Name, junit.Passed, 1, 0, "")
			}
			if i > 0 {
				r.File = "a_test.go"
			}
			results = append(results, r)
		}
		if _, err := s.Ingest(ctx, run(i, "s"), results); err != nil {
			t.Fatal(err)
		}
	}
	for table, want := range map[string]int{"tests": n, "results": 7 * n, "failure_samples": n/2*4 + n/2*samplesPerTest} {
		if got := count(t, s, table); got != want {
			t.Errorf("%s has %d rows, want %d", table, got, want)
		}
	}
	var seen, files, newest int64
	if err := s.db.QueryRow(`SELECT MAX(last_seen) - MIN(first_seen), COUNT(NULLIF(file, '')),
		(SELECT COUNT(*) FROM failure_samples WHERE message = 'm6') FROM tests`).Scan(&seen, &files, &newest); err != nil {
		t.Fatal(err)
	}
	if seen != (6*time.Hour).Milliseconds() || files != int64(n) || newest != int64(n) {
		t.Errorf("seen %d ms, %d files, %d newest samples", seen, files, newest)
	}
	written, err := s.Rescore(ctx, t0.Add(8*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"}))
	if err != nil || written != n {
		t.Fatalf("rescore = %d, %v", written, err)
	}
	list, err := s.Statuses(ctx, Filter{States: []score.State{score.New, score.Healthy}}, t0)
	if err != nil || len(list) != n {
		t.Fatalf("%d statuses, %v", len(list), err)
	}
}

func TestUploadsOfOneSuiteDoNotWaitForEachOther(t *testing.T) {
	db := testdb.Postgres(t)
	ctx := context.Background()
	s, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	results := []junit.Result{res("a", junit.Failed, 1, 1, "x"), res("b", junit.Passed, 1, 0, "")}
	first, err := s.Ingest(ctx, run(1, "s"), results)
	if err != nil {
		t.Fatal(err)
	}
	// An upload of the same tests that has not reached its last step.
	err = s.tx(ctx, func(tx *transaction) error {
		suite, err := ensureSuite(ctx, tx, "o/r", "api")
		if err != nil {
			return err
		}
		if _, err := appendResults(ctx, tx, suite, first.RunID, Run{Variant: "other", StartedAt: t0}, results, make([]string, len(results))); err != nil {
			return err
		}
		short, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err = s.Ingest(short, run(2, "s"), results)
		return err
	})
	if err != nil {
		t.Fatalf("the second upload waited: %v", err)
	}
}

func TestParallelUploadsOfTheSameTests(t *testing.T) {
	s, ctx := open(t), context.Background()
	const uploads, tests = 12, 300
	var wg sync.WaitGroup
	for i := range uploads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var results []junit.Result
			for j := range tests {
				// Every upload has another order.
				results = append(results, res(fmt.Sprintf("T%d", (j*7+i*31)%tests), junit.Failed, 1, 1, "x"))
			}
			if _, err := s.Ingest(ctx, run(i, "s"), results); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := count(t, s, "tests"); n != tests {
		t.Errorf("%d tests, want %d", n, tests)
	}
	if n := count(t, s, "results"); n != uploads*tests {
		t.Errorf("%d results, want %d", n, uploads*tests)
	}
}

func TestAutomaticQuarantineKeepsAnEntryInForce(t *testing.T) {
	s, ctx := open(t), context.Background()
	if _, err := s.Ingest(ctx, run(1, "s"), []junit.Result{res("a", junit.Passed, 1, 0, "")}); err != nil {
		t.Fatal(err)
	}
	ref := TestRef{Suite: "api", Key: "c::a"}
	auto := QuarantineRequest{Mode: ModeMute, Source: SourceAuto, Reason: "FLAKY", ExpiresAt: t0.Add(48 * time.Hour)}
	add := func(now time.Time) (added bool) {
		t.Helper()
		id, err := s.FindTest(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.tx(ctx, func(tx *transaction) (err error) { added, err = quarantineTx(ctx, tx, id, auto, now); return err }); err != nil {
			t.Fatal(err)
		}
		return added
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Owner: "@me", ExpiresAt: t0.Add(time.Hour)}, t0); err != nil {
		t.Fatal(err)
	}
	if add(t0) {
		t.Error("replaced an entry that a person made")
	}
	if !add(t0.Add(time.Hour)) {
		t.Error("did not replace an expired entry")
	}
	list, err := s.QuarantineList(ctx, QuarantineFilter{}, t0.Add(time.Hour))
	if err != nil || len(list) != 1 || list[0].Source != SourceAuto {
		t.Errorf("list = %+v, %v", list, err)
	}
	if n := count(t, s, "audit_events"); n != 2 {
		t.Errorf("%d audit events, want 2", n)
	}
}

func TestLostConnectionsAreReplaced(t *testing.T) {
	db := testdb.Postgres(t)
	ctx := context.Background()
	s, err := Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The server ends the connection of a running transaction, as a restart
	// would.
	err = s.tx(ctx, func(tx *transaction) error {
		var pid int
		if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `SELECT pg_terminate_backend(?)`, pid); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `SELECT 1`)
		if err == nil {
			return errors.New("the connection survived")
		}
		return err
	})
	if !IsBusy(err) {
		t.Errorf("err = %v, want one that asks to try again", err)
	}
	if err := s.Ping(ctx); err != nil {
		t.Errorf("no new connection: %v", err)
	}
}
