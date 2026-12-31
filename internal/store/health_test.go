package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

func TestHealth(t *testing.T) {
	st, err := Open(t.Context(), testdb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	begin := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	n := 0
	add := func(run Run, names ...string) {
		t.Helper()
		var rs []junit.Result
		for _, name := range names {
			rs = append(rs, junit.Result{Key: "c::" + name, Classname: "c", Name: name, Outcome: junit.Passed, Attempts: 1})
		}
		n++
		run.Repo, run.StartedAt, run.IdemKey = "acme/api", begin.Add(time.Duration(n)*time.Hour), fmt.Sprint(n)
		if _, err := st.Ingest(t.Context(), run, rs); err != nil {
			t.Fatal(err)
		}
	}
	add(Run{Suite: "api", Branch: "old", SHA: "a"}, "gone") // before the period
	add(Run{Suite: "api", Branch: "main", SHA: "a"}, "same", "at 1")
	add(Run{Suite: "api", Branch: "main", PR: 4}, "same", "at 2")
	add(Run{Suite: "api", Branch: "develop", SHA: "b"}, "same", "at 3")
	add(Run{Suite: "api", Branch: "develop", SHA: "b"}, "same", "at 4")
	add(Run{Suite: "web", Branch: "main", SHA: "b"}, "x")

	got, err := st.Health(t.Context(), "acme/api", begin.Add(90*time.Minute), ProtectedBranches([]string{"main"}))
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v; want two suites", got, err)
	}
	want := SuiteHealth{Suite: "api", Runs: 4, Last: begin.Add(5 * time.Hour), NoCommit: 1, Protected: 1, Tests: 5, Once: 3}
	h := got[0]
	branches, names := h.Branches, h.OnceNames
	h.Branches, h.OnceNames = nil, nil
	if fmt.Sprint(h) != fmt.Sprint(want) {
		t.Errorf("got  %+v\nwant %+v", h, want)
	}
	if !slices.Equal(branches, []string{"develop", "main"}) || !slices.Equal(names, []string{"c::at 3", "c::at 2", "c::at 1"}) {
		t.Errorf("branches %q, names %q", branches, names)
	}
	if got[1].Suite != "web" || got[1].Once != 0 {
		t.Errorf("a test of the last upload counts as gone: %+v", got[1])
	}
	if none, err := st.Health(t.Context(), "acme/other", begin, ProtectedBranches(nil)); err != nil || len(none) != 0 {
		t.Errorf("another repository has %+v, %v", none, err)
	}
}
