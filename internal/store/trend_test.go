package store

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
)

func TestTrend(t *testing.T) {
	s, ctx := open(t), context.Background()
	const day = 24
	// A test needs five runs to be FLAKY.
	upload := func(hour int, repo, suite string, results ...junit.Result) {
		t.Helper()
		for i := range 5 {
			u := run(hour, fmt.Sprint(repo, suite, hour, i))
			u.Repo, u.Suite, u.IdemKey = repo, suite, u.SHA
			if _, err := s.Ingest(ctx, u, results); err != nil {
				t.Fatal(err)
			}
		}
	}
	flaky, ok := res("a", junit.Passed, 2, 1, "race"), res("a", junit.Passed, 1, 0, "")
	upload(0, "o/r", "unit", flaky)
	upload(1, "o/r", "e2e", flaky, res("b", junit.Passed, 2, 1, "race"))
	upload(1, "o/other", "unit", ok)
	scoreAll(t, s, t0.Add(2*time.Hour))
	upload(day, "o/r", "unit", ok)
	scoreAll(t, s, t0.Add((day+1)*time.Hour))

	first := time.UnixMilli(dayOf(t0.UnixMilli())).UTC()
	type want struct{ flaky, builds int }
	for _, c := range []struct {
		repo, suite string
		since       time.Time
		want        []want
	}{
		{"", "", t0, []want{{3, 15}, {3, 5}}},
		{"o/r", "", t0, []want{{3, 10}, {3, 5}}},
		{"o/r", "e2e", t0, []want{{2, 5}, {2, 0}}},
		{"", "unit", t0, []want{{1, 10}, {1, 5}}},
		{"o/other", "", t0, []want{{0, 5}, {0, 0}}},
		{"", "", t0.Add(day * time.Hour), []want{{3, 5}}},
		{"", "none", t0, nil},
	} {
		days, err := s.Trend(ctx, c.repo, c.suite, c.since)
		if err != nil {
			t.Fatal(err)
		}
		var got []want
		for i, d := range days {
			if at := first.AddDate(0, 0, 2-len(days)+i); !d.Date.Equal(at) {
				t.Errorf("%q %q: day %d is %v, want %v", c.repo, c.suite, i, d.Date, at)
			}
			if d.FlakyTests == nil {
				t.Fatalf("%q %q: day %d was not counted", c.repo, c.suite, i)
			}
			got = append(got, want{*d.FlakyTests, d.Builds})
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q %q since %v = %v, want %v", c.repo, c.suite, c.since, got, c.want)
		}
	}
}

func TestTrendWithoutCount(t *testing.T) {
	s, ctx := open(t), context.Background()
	for i := range 8 {
		if _, err := s.Ingest(ctx, run(i*4, fmt.Sprint("s", i)), []junit.Result{res("a", junit.Passed, 2, 1, "race")}); err != nil {
			t.Fatal(err)
		}
	}
	// The first scoring after an upgrade: nobody counted on the day before.
	scoreAll(t, s, t0.Add(29*time.Hour))
	days, err := s.Trend(ctx, "", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || days[0].Builds != 4 || days[0].FlakyTests != nil || days[1].FlakyTests == nil || *days[1].FlakyTests != 1 {
		t.Fatalf("days = %+v", days)
	}

	if err := s.PruneCosts(ctx, days[1].Date.Add(keepDays)); err != nil {
		t.Fatal(err)
	}
	if days, err = s.Trend(ctx, "", "", t0); err != nil || len(days) != 1 || days[0].FlakyTests == nil {
		t.Errorf("after a year: %+v, %v", days, err)
	}
}

func TestFlakyCount(t *testing.T) {
	s, ctx := open(t), context.Background()
	const day = 24
	flaky := func(name, variant string) junit.Result {
		r := res(name, junit.Passed, 2, 1, "race")
		r.Variant = variant
		return r
	}
	upload := func(hour int, repo string, results ...junit.Result) (ids []int64) {
		t.Helper()
		for i := range 5 {
			u := run(hour, fmt.Sprint(repo, hour, i))
			u.Repo, u.IdemKey = repo, u.SHA
			r, err := s.Ingest(ctx, u, results)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, r.RunID)
		}
		return ids
	}
	check := func(when, repo string, want ...string) {
		t.Helper()
		days, err := s.Trend(ctx, repo, "", t0)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range days {
			n := "-"
			if d.FlakyTests != nil {
				n = fmt.Sprint(*d.FlakyTests)
			}
			got = append(got, fmt.Sprintf("%s: %s of %d", d.Date.Format("Jan 2"), n, d.Builds))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %q = %q, want %q", when, repo, got, want)
		}
	}
	// One test that is FLAKY in two variants, and two tests elsewhere.
	upload(0, "o/a", flaky("a", "linux"), flaky("a", "mac"))
	upload(0, "o/b", flaky("a", ""), flaky("b", ""))
	scoreAll(t, s, t0.Add(time.Hour))
	check("first day", "", "Dec 1: 3 of 10")

	// Only o/a has an upload on the next day so far.
	ids := upload(day, "o/a", flaky("a", "linux"))
	scoreAll(t, s, t0.Add((day+1)*time.Hour), ids...)
	check("first upload of a day", "", "Dec 1: 3 of 10", "Dec 2: 3 of 5")
	upload(day+2, "o/b", flaky("a", ""))
	scoreAll(t, s, t0.Add((day+3)*time.Hour))
	ids = upload(day+4, "o/a", flaky("new", ""))
	scoreAll(t, s, t0.Add((day+5)*time.Hour), ids...)
	check("later upload", "o/a", "Dec 1: 1 of 5", "Dec 2: 2 of 10")
	check("later upload", "o/b", "Dec 1: 2 of 5", "Dec 2: 2 of 5")

	// A quiet day keeps its count when the next one is scored.
	scoreAll(t, s, t0.Add(2*day*time.Hour))
	scoreAll(t, s, t0.Add(3*day*time.Hour))
	check("quiet days", "", "Dec 1: 3 of 10", "Dec 2: 4 of 15", "Dec 3: 4 of 0", "Dec 4: 4 of 0")

	// Nothing ran for longer than the scoring window.
	scoreAll(t, s, t0.Add(20*day*time.Hour))
	check("not running", "o/b", "Dec 1: 2 of 5", "Dec 2: 2 of 5", "Dec 3: 2 of 0", "Dec 4: 2 of 0", "Dec 21: 0 of 0")
}

func TestTestDays(t *testing.T) {
	s, ctx := open(t), context.Background()
	for i, r := range []junit.Result{
		res("a", junit.Passed, 2, 1, "race"), res("a", junit.Failed, 1, 1, "race"), res("a", junit.Passed, 1, 0, ""),
		res("a", junit.Skipped, 1, 0, ""),
	} {
		if _, err := s.Ingest(ctx, run(i, fmt.Sprint("s", i)), []junit.Result{r, res("b", junit.Failed, 1, 1, "x")}); err != nil {
			t.Fatal(err)
		}
	}
	// One run with three variants.
	variant := func(name string, r junit.Result) junit.Result { r.Variant = name; return r }
	if _, err := s.Ingest(ctx, run(48, "later"), []junit.Result{variant("chrome", res("a", junit.Failed, 1, 1, "race")),
		variant("firefox", res("a", junit.Failed, 1, 1, "race")), variant("safari", res("a", junit.Passed, 2, 1, "race"))}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM tests WHERE key = ?`, res("a", junit.Passed, 1, 0, "").Key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	first := time.UnixMilli(dayOf(t0.UnixMilli())).UTC()
	want := []TestDay{{first, 3, 1, 1}, {first.AddDate(0, 0, 2), 1, 1, 0}}
	if got, err := s.TestDays(ctx, id, t0); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("days = %+v, %v, want %+v", got, err, want)
	}
	if got, err := s.TestDays(ctx, id, t0.Add(30*time.Hour)); err != nil || !reflect.DeepEqual(got, want[1:]) {
		t.Errorf("later days = %+v, %v, want %+v", got, err, want[1:])
	}
}
