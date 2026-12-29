package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestListFilters(t *testing.T) {
	s, ctx := open(t), context.Background()
	upload := func(i int, repo, suite string, owners map[string]string, results ...junit.Result) {
		t.Helper()
		u := run(i, "sha")
		u.Repo, u.Suite, u.Owners = repo, suite, owners
		if _, err := s.Ingest(ctx, u, results); err != nil {
			t.Fatal(err)
		}
	}
	lock := res("Lock", junit.Failed, 1, 1, "dial tcp: Connection refused")
	lock.File = "store/lock_test.go"
	upload(0, "o/a", "unit", map[string]string{"c::Lock": "@acme/db @acme/core"}, lock, res("a_b", junit.Passed, 1, 0, ""), res("axb", junit.Passed, 1, 0, ""))
	upload(1, "o/a", "e2e", map[string]string{"c::Pay": "@acme/dba"}, res("Pay", junit.Failed, 1, 1, "expected 100% but got 5"))
	upload(2, "o/b", "unit", nil, res("Lock", junit.Passed, 1, 0, ""))
	now := t0.Add(3 * time.Hour)
	scoreAll(t, s, now)
	quarantine := func(repo, suite, key, owner string, until time.Time) {
		t.Helper()
		if err := s.Quarantine(ctx, QuarantineRequest{TestRef: TestRef{Repo: repo, Suite: suite, Key: key}, Mode: ModeMute, Owner: owner, ExpiresAt: until, Actor: "me"}, t0); err != nil {
			t.Fatal(err)
		}
	}
	quarantine("o/a", "e2e", "c::Pay", "Jane Doe", time.Time{})
	quarantine("o/b", "unit", "c::Lock", "", t0.Add(time.Hour)) // has expired
	for _, u := range []struct {
		name         string
		broken, lost int
	}{{"Lock", 1, 50}, {"Pay", 3, 10}, {"a_b", 0, 90}} {
		if _, err := s.exec(ctx, `UPDATE test_status SET builds_broken = ?, lost_ms = ? WHERE test_id IN
			(SELECT t.id FROM tests t JOIN suites su ON su.id = t.suite_id WHERE t.name = ? AND su.repo_id = (SELECT id FROM repos WHERE name = 'o/a'))`, u.broken, u.lost, u.name); err != nil {
			t.Fatal(err)
		}
	}

	yes, no := true, false
	for _, c := range []struct {
		name string
		f    Filter
		want []string
	}{
		{"default order", Filter{}, []string{"Pay", "Lock", "a_b", "b:Lock", "axb"}},
		{"by time", Filter{Sort: SortTime}, []string{"a_b", "Lock", "Pay", "b:Lock", "axb"}},
		{"by name", Filter{Sort: SortName, Repo: "o/a"}, []string{"Pay", "Lock", "a_b", "axb"}},
		{"page", Filter{Limit: 2, Offset: 1}, []string{"Lock", "a_b"}},
		{"past the end", Filter{Limit: 2, Offset: 9}, nil},
		{"repository and suite", Filter{Repo: "o/a", Suite: "e2e"}, []string{"Pay"}},
		{"key in another case", Filter{Search: "LOCK"}, []string{"Lock", "b:Lock"}},
		{"file", Filter{Search: "store/lock_"}, []string{"Lock"}},
		{"error", Filter{Search: "connection REFUSED"}, []string{"Lock"}},
		{"words in different places", Filter{Search: " refused  lock_test "}, []string{"Lock"}},
		{"one word missing", Filter{Search: "refused Pay"}, nil},
		{"underscore is no wildcard", Filter{Search: "a_b"}, []string{"a_b"}},
		{"percent is no wildcard", Filter{Search: "100% 5%"}, nil},
		{"percent", Filter{Search: "100%"}, []string{"Pay"}},
		{"no pattern", Filter{Search: ".*"}, nil},
		{"parenthesis", Filter{Search: "("}, nil},
		{"punctuation in an error", Filter{Search: "tcp: refused"}, []string{"Lock"}},
		{"escape character", Filter{Search: "!"}, nil},
		{"NUL after the end of a key", Filter{Search: "Lock\x00"}, nil},
		{"error in another suite", Filter{Search: "refused", Suite: "e2e"}, nil},
		{"error in this repository", Filter{Search: "refused", Repo: "o/a"}, []string{"Lock"}},
		{"one of the owners", Filter{Owner: "@ACME/db"}, []string{"Lock"}},
		{"the other owner", Filter{Owner: "@acme/core"}, []string{"Lock"}},
		{"all owners", Filter{Owner: "@acme/db @acme/core"}, []string{"Lock"}},
		{"part of an owner", Filter{Owner: "@acme"}, nil},
		{"owner of the quarantine", Filter{Owner: "jane doe"}, []string{"Pay"}},
		{"replaced owner", Filter{Owner: "@acme/dba"}, nil},
		{"no owner", Filter{Owner: NoOwner}, []string{"a_b", "b:Lock", "axb"}},
		{"in quarantine", Filter{Quarantined: &yes}, []string{"Pay"}},
		{"not in quarantine", Filter{Quarantined: &no}, []string{"Lock", "a_b", "b:Lock", "axb"}},
		{"state", Filter{States: []score.State{score.Flaky}}, nil},
	} {
		rows, err := s.Statuses(ctx, c.f, now)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var got []string
		for _, r := range rows {
			name := r.Name
			if r.Repo == "o/b" {
				name = "b:" + name
			}
			got = append(got, name)
			if want := map[bool]string{true: string(ModeMute)}[name == "Pay"]; r.Quarantine != want {
				t.Errorf("%s: %s has quarantine %q, want %q", c.name, name, r.Quarantine, want)
			}
		}
		// Tests without costs are ordered by score, which is not the point here.
		if c.f.Sort == "" || c.f.Sort == SortTime {
			sortTail(got)
			sortTail(c.want)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		counts, err := s.StateCounts(ctx, c.f, now)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		n := 0
		for _, v := range counts {
			n += v
		}
		if c.f.Limit == 0 && len(c.f.States) == 0 && n != len(c.want) {
			t.Errorf("%s: counts add up to %d, want %d", c.name, n, len(c.want))
		}
	}
	if _, err := s.Statuses(ctx, Filter{Sort: "bogus"}, now); err == nil {
		t.Error("accepts an unknown order")
	}
	suites, err := s.Suites(ctx)
	if want := []SuiteRef{{"o/a", "e2e"}, {"o/a", "unit"}, {"o/b", "unit"}}; err != nil || !slices.Equal(suites, want) {
		t.Errorf("suites = %v, %v, want %v", suites, err, want)
	}
}

func TestSearchNonASCII(t *testing.T) {
	s, ctx := open(t), context.Background()
	r := res("Übung", junit.Failed, 1, 1, "Größe überschritten")
	r.File = "prüfung/ärger_test.go"
	if _, err := s.Ingest(ctx, run(0, "sha"), []junit.Result{r, res("Ubung", junit.Passed, 1, 0, "")}); err != nil {
		t.Fatal(err)
	}
	scoreAll(t, s, t0.Add(time.Hour))
	for q, want := range map[string]int{"übung": 1, "ÜBUNG": 1, "ubung": 1, "ÄRGER_": 1, "GRÖSSE": 0, "größe": 1, "ÜBERSCHRITTEN": 1, "bung": 2, "ü%": 0} {
		if rows, err := s.Statuses(ctx, Filter{Search: q}, t0.Add(time.Hour)); err != nil || len(rows) != want {
			t.Errorf("%s: %d tests, %v, want %d", q, len(rows), err, want)
		}
	}
}

// sortTail orders the tests without costs at the end of a list.
func sortTail(names []string) {
	i := slices.IndexFunc(names, func(n string) bool { return n == "b:Lock" || n == "axb" })
	if i >= 0 {
		slices.Sort(names[i:])
	}
}
