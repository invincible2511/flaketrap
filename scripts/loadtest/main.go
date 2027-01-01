// Command loadtest measures a flaketrap server that already holds two weeks
// of results, which is what scoring reads. It prints one markdown table row
// per measurement. Point it at an empty database that you can throw away:
//
//	go build -o flaketrap ./cmd/flaketrap
//	go run ./scripts/loadtest -bin ./flaketrap -db load.db -suites 1
//
// It also runs inside the source of an older version, to compare with it.
//
// One suite stands for 5,000 tests and 200 runs, so 1M results, a day.
package main

import (
	"bufio"
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/invincible2511/flaketrap/internal/api"
	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	testsPerSuite = 5000
	runsPerDay    = 200
	addr          = "127.0.0.1:18099"
)

var days int

func main() {
	log.SetFlags(log.Ltime)
	bin := flag.String("bin", "./flaketrap", "flaketrap `binary`")
	db := flag.String("db", "load.db", "empty `database`, as for flaketrap serve")
	suites := flag.Int("suites", 1, "number of suites; each adds 1M results a day")
	period := flag.Duration("for", time.Minute, "how long to upload reports")
	flag.IntVar(&days, "days", 14, "days of history; scoring reads 14")
	parallel := flag.Int("parallel", 4, "uploads at the same time")
	flag.Parse()
	if err := measure(context.Background(), *bin, *db, *suites, *parallel, *period); err != nil {
		log.Fatal(err)
	}
}

// slow is what makes an upload worth a line in the log.
const slow = 4 * time.Second

// walSize returns 0 for PostgreSQL.
func walSize(db string) int64 {
	info, err := os.Stat(db + "-wal")
	if err != nil {
		return 0
	}
	return info.Size()
}

func suiteName(i int) string { return fmt.Sprintf("suite-%d", i) }

func measure(ctx context.Context, bin, db string, suites, parallel int, period time.Duration) error {
	at := time.Now()
	if err := seed(ctx, db, suites); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	log.Printf("seeded %d results in %s", suites*testsPerSuite*runsPerDay*days, time.Since(at).Round(time.Second))

	secret, err := exec.Command(bin, "token", "create", "-db", db, "-scope", "admin").Output()
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	srv := exec.Command(bin, "serve", "-db", db, "-addr", addr, "-rate", "1000", "-burst", "1000")
	srv.Stderr = os.Stderr
	if err := srv.Start(); err != nil {
		return err
	}
	started := time.Now()
	defer func() { _ = srv.Process.Kill(); _ = srv.Wait() }()

	fmt.Printf("\n| %d suites, %dM results a day | |\n|---|---|\n", suites, suites)
	row := func(name, format string, args ...any) {
		fmt.Printf("| %s | %s |\n", name, fmt.Sprintf(format, args...))
	}

	if err := until(ctx, 20*time.Minute, func() bool { return metric("flaketrap_rescore_last_seconds") > 0 }); err != nil {
		return fmt.Errorf("first full rescore: %w", err)
	}
	row("Full rescore", "%.1f s", metric("flaketrap_rescore_last_seconds"))
	// What comes after it at the first start must not slow down the uploads.
	conn, err := open(db)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := until(ctx, 20*time.Minute, func() bool {
		var n int
		err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM background_jobs WHERE name = 'full_rescore'`).Scan(&n)
		return err == nil && n > 0
	}); err != nil {
		return fmt.Errorf("end of the first full rescore: %w", err)
	}

	memory := func(when string) {
		if peak := peakMemory(srv.Process.Pid); peak != "" {
			row("Most memory the server used "+when, "%s", peak)
		}
	}
	memory("until then")

	dir, err := os.MkdirTemp("", "loadtest")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	report := filepath.Join(dir, "r.xml")
	if err := writeReport(report); err != nil {
		return err
	}
	client := api.NewClient("http://"+addr, strings.TrimSpace(string(secret)), "loadtest")
	upload := func(i int) (int64, error) {
		res, err := client.Upload(ctx, api.UploadMeta{Repo: "load/test", Suite: suiteName(i % suites), SHA: fmt.Sprintf("new%d", i/2),
			Branch: "main", RunID: strconv.Itoa(i), StartedAt: time.Now()}, []string{report})
		return res.RunID, err
	}

	var (
		mu    sync.Mutex
		times []time.Duration
		wg    sync.WaitGroup
		fail  error
	)
	stopWatch, largest := make(chan struct{}), make(chan int64)
	go func() {
		var most int64
		for {
			most = max(most, walSize(db))
			select {
			case <-stopWatch:
				largest <- most
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	// The server scores new uploads on every full minute after its start.
	// Starting halfway gives each version the same work during the uploads,
	// however long its first scoring took.
	time.Sleep(time.Minute - (time.Since(started)+30*time.Second)%time.Minute)
	next := make(chan int)
	at = time.Now()
	for range parallel {
		wg.Go(func() {
			for i := range next {
				start := time.Now()
				_, err := upload(i)
				took := time.Since(start)
				if took > slow {
					log.Printf("an upload took %s, %s after the start; write-ahead log %d MB, pending runs %v", took.Round(time.Millisecond),
						time.Since(at).Round(time.Millisecond), walSize(db)>>20, metric("flaketrap_pending_runs"))
				}
				mu.Lock()
				times = append(times, took)
				if err != nil {
					fail = err
				}
				mu.Unlock()
			}
		})
	}
	uploads := 0
	for ; time.Since(at) < period; uploads++ {
		next <- uploads
	}
	close(next)
	wg.Wait()
	if fail != nil {
		return fmt.Errorf("upload: %w", fail)
	}
	took := time.Since(at)
	row("Uploads of 5,000 tests, "+strconv.Itoa(parallel)+" at a time", "%.0f a minute", float64(uploads)/took.Minutes())
	row("One upload", "%s", quantiles(times))
	memory("until the end of the uploads")

	at = time.Now()
	if err := until(ctx, 20*time.Minute, func() bool { return metric("flaketrap_pending_runs") == 0 }); err != nil {
		return fmt.Errorf("scoring: %w", err)
	}
	row("Until all of them are scored", "%.0f s", time.Since(at).Seconds())

	close(stopWatch)
	if most := <-largest; most > 0 {
		row("Largest write-ahead log", "%d MB", most/1e6)
	}

	// What a pull request waits for at the end of a CI job.
	times = nil
	for i := range 5 {
		id, err := upload(uploads + i)
		if err != nil {
			return err
		}
		start := time.Now()
		if _, err := client.RunSummary(ctx, id); err != nil {
			return fmt.Errorf("summary: %w", err)
		}
		times = append(times, time.Since(start))
	}
	row("Summary right after an upload", "%s", quantiles(times))

	if err := until(ctx, 20*time.Minute, func() bool { return metric("flaketrap_pending_runs") == 0 }); err != nil {
		return fmt.Errorf("scoring: %w", err)
	}
	times = nil
	for i := range 20 {
		start := time.Now()
		if _, err := client.Tests(ctx, "load/test", suiteName(i%suites), []string{"flaky", "broken"}); err != nil {
			return fmt.Errorf("tests: %w", err)
		}
		times = append(times, time.Since(start))
	}
	row("List of flaky and broken tests", "%s", quantiles(times))

	memory("in all")
	size, err := databaseSize(ctx, db)
	if err != nil {
		return err
	}
	row("Database size", "%.1f GB", float64(size)/1e9)
	if n := metric("flaketrap_rescore_errors_total"); n != 0 {
		return fmt.Errorf("%v rescores failed", n)
	}
	return nil
}

func open(db string) (*sql.DB, error) {
	if store.IsPostgres(db) {
		return sql.Open("pgx", db)
	}
	return sql.Open("sqlite", db+"?_pragma=busy_timeout(5000)")
}

func outcome(test int) junit.Result {
	return junit.Result{Classname: "com.example.shop.CheckoutServiceTest", Name: fmt.Sprintf("handlesOrderNumber%d", test),
		Key:     fmt.Sprintf("com.example.shop.CheckoutServiceTest::handlesOrderNumber%d", test),
		Outcome: junit.Passed, Attempts: 1, DurationMS: 12}
}

// seed ingests one run per suite and multiplies it. One test in 200 fails
// now and then, one in 1,000 always.
func seed(ctx context.Context, db string, suites int) error {
	st, err := store.Open(ctx, db)
	if err != nil {
		return err
	}
	defer st.Close()
	first := time.Now().Add(-time.Duration(days*24-1) * time.Hour)
	results := make([]junit.Result, testsPerSuite)
	for i := range results {
		results[i] = outcome(i)
	}
	for i := range suites {
		if _, err := st.Ingest(ctx, store.Run{Repo: "load/test", Suite: suiteName(i), SHA: "s0", Branch: "main",
			StartedAt: first, IdemKey: fmt.Sprintf("first-%d", i)}, results); err != nil {
			return err
		}
	}
	conn, err := open(db)
	if err != nil {
		return err
	}
	defer conn.Close()
	runs := runsPerDay*days - 1
	step := int64(days*24-2) * time.Hour.Milliseconds() / int64(runs)
	numbers := `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ` + strconv.Itoa(runs) + `) `
	failed := `CASE WHEN r.test_id % 1000 = 0 OR (r.test_id % 200 = 0 AND ru.id % 7 = 0) THEN `
	queries := []string{
		numbers + `INSERT INTO runs (suite_id, sha, branch, pr, total, failed, started_at, created_at, idem_key)
			SELECT su.id, 's' || (n.i / 2), CASE WHEN n.i % 4 < 2 THEN 'main' ELSE 'feature-' || (n.i % 50) END, CASE WHEN n.i % 4 < 2 THEN 0 ELSE n.i END,
				5000, 10, ru.started_at + n.i * ` + strconv.FormatInt(step, 10) + `, 1, 'seed-' || su.id || '-' || n.i
			FROM n, suites su JOIN runs ru ON ru.suite_id = su.id
			ORDER BY n.i, su.id`,
		`INSERT INTO results (run_id, test_id, outcome, attempts, failed_attempts, duration_ms, failure_fp)
			SELECT ru.id, r.test_id, ` + failed + `'failed' ELSE 'passed' END, 1, ` + failed + `1 ELSE 0 END, 12, ''
			FROM runs ru JOIN runs f ON f.suite_id = ru.suite_id AND f.idem_key LIKE 'first-%' JOIN results r ON r.run_id = f.id
			WHERE ru.idem_key LIKE 'seed-%' ORDER BY ru.id, r.test_id`,
		`DELETE FROM pending_runs`,
	}
	// Versions before v0.0.5 have no such table.
	if _, err := conn.ExecContext(ctx, `SELECT 1 FROM failures LIMIT 1`); err == nil {
		queries = append(queries, `INSERT INTO failures (run_id, test_id, variant, red, lost_ms, failure_fp, muted)
			SELECT run_id, test_id, variant, outcome = 'failed', duration_ms, failure_fp, FALSE FROM results WHERE failed_attempts > 0`)
	}
	if store.IsPostgres(db) {
		queries = append(queries, `VACUUM ANALYZE`)
	} else {
		queries = append(queries, `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	for _, q := range queries {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func writeReport(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	fmt.Fprintln(w, `<testsuite name="load">`)
	for i := range testsPerSuite {
		r := outcome(i)
		fmt.Fprintf(w, `<testcase classname="%s" name="%s" time="0.012">`, r.Classname, r.Name)
		if i%200 == 0 {
			fmt.Fprint(w, `<failure message="timeout">java.net.SocketTimeoutException: Read timed out</failure>`)
		}
		fmt.Fprintln(w, `</testcase>`)
	}
	fmt.Fprintln(w, `</testsuite>`)
	if err := w.Flush(); err != nil {
		return err
	}
	return f.Close()
}

// metric reads one metric; -1 while the server does not answer.
func metric(name string) float64 {
	res, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		return -1
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	for lines.Scan() {
		if v, ok := strings.CutPrefix(lines.Text(), name+" "); ok {
			f, err := strconv.ParseFloat(v, 64)
			if err == nil {
				return f
			}
		}
	}
	return -1
}

func until(ctx context.Context, limit time.Duration, done func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for !done() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

func quantiles(times []time.Duration) string {
	slices.Sort(times)
	at := func(q float64) time.Duration { return times[int(q*float64(len(times)-1))].Round(time.Millisecond) }
	return fmt.Sprintf("median %s, slowest %s", at(0.5), at(1))
}

// peakMemory works on Linux only.
func peakMemory(pid int) string {
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(status)) {
		if v, ok := strings.CutPrefix(line, "VmHWM:"); ok {
			kb, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), " kB"))
			return fmt.Sprintf("%d MB", kb/1000)
		}
	}
	return ""
}

func databaseSize(ctx context.Context, db string) (int64, error) {
	if !store.IsPostgres(db) {
		info, err := os.Stat(db)
		if err != nil {
			return 0, err
		}
		return info.Size(), nil
	}
	conn, err := open(db)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	var n int64
	err = conn.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&n)
	return n, err
}
