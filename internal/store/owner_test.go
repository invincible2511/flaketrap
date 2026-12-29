package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
)

func TestOwners(t *testing.T) {
	s, ctx := open(t), context.Background()
	upload := func(i int, owners map[string]string) {
		t.Helper()
		r := run(i, "s"+string(rune('a'+i)))
		r.Owners = owners
		if _, err := s.Ingest(ctx, r, []junit.Result{
			res("a", junit.Passed, 2, 1, "boom"), res("b", junit.Passed, 2, 1, "boom"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when, a, b string) {
		t.Helper()
		for key, w := range map[string]string{"c::a": a, "c::b": b} {
			id, err := s.FindTest(ctx, TestRef{Suite: "api", Key: key})
			if err != nil {
				t.Fatal(err)
			}
			d, err := s.Test(ctx, id, 1, t0)
			if err != nil {
				t.Fatal(err)
			}
			if d.Owner != w {
				t.Errorf("%s: owner of %s is %q, want %q", when, key, d.Owner, w)
			}
		}
	}
	upload(0, nil)
	want("nothing known", "", "")
	upload(1, map[string]string{"c::a": "@a  @b\n", "c::b": "@b", "c::unknown": "@x"})
	want("first owners", "@a @b", "@b")
	upload(2, map[string]string{"c::b": ""})
	want("one left out, one without an owner", "@a @b", "")
	upload(3, map[string]string{"c::a": strings.Repeat("@toolong", 20) + " " + strings.Repeat("@x", 50), "c::b": "@b\x00\xff"})
	want("text that does not fit", strings.Repeat("@toolong", 20)+" ...", "@b")

	upload(4, map[string]string{"c::a": "@a", "c::b": "@b"})
	if _, err := s.Rescore(ctx, t0.Add(5*time.Hour), score.DefaultConfig(), ProtectedBranches([]string{"main"})); err != nil {
		t.Fatal(err)
	}
	ref := TestRef{Suite: "api", Key: "c::a"}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	entry := func() QuarantineEntry {
		t.Helper()
		q, err := s.QuarantineList(ctx, QuarantineFilter{}, t0)
		if err != nil || len(q) != 1 {
			t.Fatalf("quarantine = %+v, %v", q, err)
		}
		return q[0]
	}
	if e := entry(); e.Owner != "@a" || e.OwnerGiven != "" {
		t.Errorf("entry without an owner of its own: %q, given %q", e.Owner, e.OwnerGiven)
	}
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Owner: "@me", Actor: "me"}, t0); err != nil {
		t.Fatal(err)
	}
	if e := entry(); e.Owner != "@me" || e.OwnerGiven != "@me" {
		t.Errorf("entry with an owner of its own: %q, given %q", e.Owner, e.OwnerGiven)
	}
	want("given by hand", "@me", "@b")

	rows, err := s.Statuses(ctx, Filter{}, t0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("statuses = %+v, %v", rows, err)
	}
	notices, err := s.StateNotices(ctx, t0, t0)
	if err != nil || len(notices) != 2 {
		t.Fatalf("notices = %+v, %v", notices, err)
	}
	sum, err := s.RunSummary(ctx, 1, t0)
	if err != nil || len(sum.Tests) != 2 {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	for i := range 2 {
		for what, o := range map[string][2]string{
			"status": {rows[i].Key, rows[i].Owner}, "notice": {notices[i].Key, notices[i].Owner}, "run": {sum.Tests[i].Key, sum.Tests[i].Owner},
		} {
			if w := map[string]string{"c::a": "@me", "c::b": "@b"}[o[0]]; o[1] != w {
				t.Errorf("%s of %s: owner %q, want %q", what, o[0], o[1], w)
			}
		}
	}

	ends := t0.Add(24 * time.Hour)
	if err := s.Quarantine(ctx, QuarantineRequest{TestRef: ref, Owner: "@me", Actor: "me", ExpiresAt: ends}, t0); err != nil {
		t.Fatal(err)
	}
	for now, w := range map[time.Time]string{ends.Add(-time.Second): "@me", ends: "@a"} {
		rows, err := s.Statuses(ctx, Filter{}, now)
		if err != nil {
			t.Fatal(err)
		}
		notices, err := s.StateNotices(ctx, t0, now)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := s.RunSummary(ctx, 1, now)
		if err != nil {
			t.Fatal(err)
		}
		d, err := s.Test(ctx, rows[0].TestID, 1, now)
		if err != nil {
			t.Fatal(err)
		}
		if rows[0].Owner != w || notices[0].Owner != w || sum.Tests[0].Owner != w || d.Owner != w {
			t.Errorf("at %s: owners %q, %q, %q, %q, want %q", now, rows[0].Owner, notices[0].Owner, sum.Tests[0].Owner, d.Owner, w)
		}
	}
	if err := s.Unquarantine(ctx, ref, "me", t0); err != nil {
		t.Fatal(err)
	}
	want("out of quarantine", "@a", "@b")
}
