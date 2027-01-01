package store

import (
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
)

// An upload does not write every test again, but what the times and the file
// of a test are used for must stay right.
func TestSeenTimes(t *testing.T) {
	s := open(t)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	n := 0
	upload := func(after time.Duration, file string) {
		t.Helper()
		n++
		if _, err := s.Ingest(t.Context(), Run{Repo: "acme/api", Suite: "api", StartedAt: start.Add(after), IdemKey: time.Duration(n).String()},
			[]junit.Result{{Key: "c::a", Classname: "c", Name: "a", File: file, Outcome: junit.Passed, Attempts: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, first, last time.Duration, file string) {
		t.Helper()
		var f, l int64
		var got string
		if err := s.db.QueryRowContext(t.Context(), `SELECT first_seen, last_seen, file FROM tests WHERE key = ?`, "c::a").Scan(&f, &l, &got); err != nil {
			t.Fatal(err)
		}
		if f, l := time.UnixMilli(f).Sub(start), time.UnixMilli(l).Sub(start); f != first || l != last || got != file {
			t.Errorf("%s: seen from %v to %v in %q, want %v to %v in %q", what, f, l, got, first, last, file)
		}
	}
	upload(0, "")
	check("new", 0, 0, "")
	upload(time.Minute, "")
	check("seen twice", 0, time.Minute, "")
	upload(2*time.Minute, "")
	check("soon after", 0, time.Minute, "")
	upload(3*time.Minute, "a.py")
	check("with a file", 0, 3*time.Minute, "a.py")
	upload(4*time.Minute, "b.py")
	check("with another file", 0, 3*time.Minute, "a.py")
	upload(2*time.Hour, "a.py")
	check("long after", 0, 2*time.Hour, "a.py")
	upload(-time.Hour, "")
	check("an older run", -time.Hour, 2*time.Hour, "a.py")
	upload(2*time.Hour+time.Minute, "")
	d, err := s.Test(t.Context(), 1, 10, start)
	if err != nil || d.LastSeen.Sub(start) != 2*time.Hour+time.Minute || len(d.History) != n {
		t.Errorf("the page says last seen %v after %d runs, %v", d.LastSeen, len(d.History), err)
	}
}
