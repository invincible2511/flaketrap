package store

import (
	"context"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestSameTreeIsSameCode(t *testing.T) {
	type upload struct{ sha, tree string }
	cases := []struct {
		name         string
		failed, pass upload
		commits      int
		mixed        int
	}{
		{"squashed", upload{"s1", "t1"}, upload{"s2", "t1"}, 1, 1},
		{"other files", upload{"s1", "t1"}, upload{"s2", "t2"}, 2, 0},
		{"one upload of the commit does not know the tree", upload{"s1", ""}, upload{"s1", "t1"}, 1, 1},
		{"trees unknown", upload{"s1", ""}, upload{"s2", ""}, 2, 0},
		{"only trees known", upload{"", "t1"}, upload{"", "t1"}, 1, 1},
		{"nothing known", upload{}, upload{}, 2, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, ctx := open(t), context.Background()
			for i, u := range []upload{c.failed, c.pass} {
				r := run(i, u.sha)
				r.Tree = u.tree
				result := res("a", junit.Passed, 1, 0, "")
				if i == 0 {
					r.Branch, r.PR = "topic", 7
					result = res("a", junit.Failed, 1, 1, "boom")
				}
				if _, err := s.Ingest(ctx, r, []junit.Result{result}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Rescore(ctx, t0.Add(3*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
				t.Fatal(err)
			}
			rows, err := s.Statuses(ctx, Filter{}, t0)
			if err != nil || len(rows) != 1 {
				t.Fatalf("statuses = %+v, %v", rows, err)
			}
			if got := rows[0]; got.Commits != c.commits || got.MixedCommits != c.mixed {
				t.Errorf("%d commits, %d mixed; want %d and %d", got.Commits, got.MixedCommits, c.commits, c.mixed)
			}
		})
	}
}

// An upload to one repository must not redefine a commit of another.
func TestTreesStayInTheirSuite(t *testing.T) {
	s, ctx := open(t), context.Background()
	for i, sha := range []string{"s1", "s2"} {
		forged := run(10+i, sha)
		forged.Repo, forged.Tree = "evil/r", "t1"
		honest := run(i, sha)
		result := res("a", junit.Passed, 1, 0, "")
		if i == 0 {
			result = res("a", junit.Failed, 1, 1, "boom")
		}
		for _, r := range []Run{honest, forged} {
			if _, err := s.Ingest(ctx, r, []junit.Result{result}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.Rescore(ctx, t0.Add(20*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Statuses(ctx, Filter{Repo: "o/r"}, t0)
	if err != nil || len(rows) != 1 || rows[0].MixedCommits != 0 {
		t.Fatalf("statuses = %+v, %v; want no mixed commit", rows, err)
	}
}

// A flake before the squash and one after it are two, as without trees.
func TestTreeTakesNoEvidenceAway(t *testing.T) {
	for _, tree := range []string{"", "t1"} {
		s, ctx := open(t), context.Background()
		for i, sha := range []string{"s1", "s1", "s2", "s2", "s3", "s4"} {
			r := run(i, sha)
			if i < 4 {
				r.Tree = tree
			}
			result := res("a", junit.Passed, 1, 0, "")
			if i == 0 || i == 2 {
				result = res("a", junit.Failed, 1, 1, "boom")
			}
			if _, err := s.Ingest(ctx, r, []junit.Result{result}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Rescore(ctx, t0.Add(7*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
			t.Fatal(err)
		}
		rows, err := s.Statuses(ctx, Filter{}, t0)
		if err != nil || len(rows) != 1 || rows[0].Commits != 4 || rows[0].MixedCommits != 2 || rows[0].State != score.Flaky {
			t.Errorf("tree %q: statuses = %+v, %v; want FLAKY with 2 of 4 commits mixed", tree, rows, err)
		}
	}
}
