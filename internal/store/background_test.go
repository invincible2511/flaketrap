package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/invincible2511/flaketrap/internal/junit"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/testdb"
)

// pair opens one PostgreSQL database twice, as two servers do.
func pair(t *testing.T) (a, b *Store) {
	t.Helper()
	db := testdb.Postgres(t)
	var out [2]*Store
	for i := range out {
		s, err := Open(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		out[i] = s
	}
	return out[0], out[1]
}

func TestLocks(t *testing.T) {
	s, ctx := open(t), context.Background()
	err := s.WithLock(ctx, LockScore, func(*Store) error {
		if got, err := s.TryLock(ctx, LockScore, func(*Store) error { return nil }); got || err != nil {
			t.Errorf("taken twice: %v, %v", got, err)
		}
		if got, err := s.TryLock(ctx, LockNotify, func(*Store) error { return nil }); !got || err != nil {
			t.Errorf("another lock: %v, %v", got, err)
		}
		short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
		defer cancel()
		if err := s.WithLock(short, LockScore, func(*Store) error { return nil }); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiting ended with %v", err)
		}
		return errors.New("failed")
	})
	if err == nil || err.Error() != "failed" {
		t.Errorf("err = %v", err)
	}
	if got, err := s.TryLock(ctx, LockScore, func(*Store) error { return nil }); !got || err != nil {
		t.Errorf("not released after an error: %v, %v", got, err)
	}
}

func TestLocksCoverOneInstallation(t *testing.T) {
	a, b := pair(t)
	other := open(t) // another schema of the same database
	ctx := context.Background()
	nop := func(*Store) error { return nil }
	if err := a.WithLock(ctx, LockScore, func(*Store) error {
		if got, err := b.TryLock(ctx, LockScore, nop); got || err != nil {
			t.Errorf("two servers hold the lock: %v, %v", got, err)
		}
		if got, err := other.TryLock(ctx, LockScore, nop); !got || err != nil {
			t.Errorf("another installation is locked out: %v, %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := b.TryLock(ctx, LockScore, nop); !got || err != nil {
		t.Errorf("not released: %v, %v", got, err)
	}
}

func TestALostLockStopsItsHolder(t *testing.T) {
	a, b := pair(t)
	ctx := context.Background()
	res, err := a.Ingest(ctx, run(1, "s"), []junit.Result{res("a", junit.Passed, 1, 0, "")})
	if err != nil {
		t.Fatal(err)
	}
	err = a.WithLock(ctx, LockScore, func(a *Store) error {
		if err := a.Held(ctx); err != nil {
			t.Errorf("held: %v", err)
		}
		var pid int
		if err := a.conn.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if _, err := b.db.ExecContext(ctx, `SELECT pg_terminate_backend(?, 5000)`, pid); err != nil {
			t.Fatal(err)
		}
		if got, err := b.TryLock(ctx, LockScore, func(*Store) error { return nil }); !got || err != nil {
			t.Errorf("the next server does not get the lock: %v, %v", got, err)
		}
		_, err := a.RescoreRuns(ctx, []int64{res.RunID}, t0.Add(2*time.Hour), score.DefaultConfig(), ProtectedBranches(nil))
		if a.Held(ctx) == nil {
			t.Error("the lock still counts as held")
		}
		return err
	})
	if !IsBusy(err) {
		t.Errorf("err = %v, want one that asks to try again", err)
	}
	if n := count(t, b, "test_status"); n != 0 {
		t.Errorf("wrote %d statuses without the lock", n)
	}
	if ids, err := b.PendingRuns(ctx); err != nil || len(ids) != 1 {
		t.Errorf("pending = %v, %v", ids, err)
	}
	if err := a.Ping(ctx); err != nil {
		t.Errorf("the store is unusable afterwards: %v", err)
	}
}

func TestPendingRuns(t *testing.T) {
	s, ctx := open(t), context.Background()
	prot, cfg, now := ProtectedBranches(nil), score.DefaultConfig(), t0.Add(24*time.Hour)
	results := []junit.Result{res("a", junit.Passed, 1, 0, "")}
	var ids []int64
	for i := range 3 {
		for range 2 { // the second upload is a duplicate
			got, err := s.Ingest(ctx, run(i, "s"), results)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, got.RunID)
		}
	}
	ids = slices.Compact(ids)
	want := func(want ...int64) {
		t.Helper()
		if got, err := s.PendingRuns(ctx); err != nil || !slices.Equal(got, want) {
			t.Fatalf("pending = %v, %v; want %v", got, err, want)
		}
	}
	want(ids...)
	if _, err := s.RescoreRuns(ctx, ids[:1], now, cfg, prot); err != nil {
		t.Fatal(err)
	}
	want(ids[1:]...)
	for _, tt := range []struct {
		ids  []int64
		want bool
	}{{nil, false}, {ids[:1], false}, {ids, true}, {append(make([]int64, 2*maxRunIDs), ids[2]), true}} {
		if got, err := s.AnyPending(ctx, tt.ids...); err != nil || got != tt.want {
			t.Errorf("AnyPending of %d runs = %v, %v", len(tt.ids), got, err)
		}
	}
	// Deleting a run that was never scored must not fail.
	if _, err := s.Retain(ctx, t0.Add(90*time.Minute), 0); err != nil {
		t.Fatal(err)
	}
	want(ids[2])
	if _, err := s.Rescore(ctx, now, cfg, prot); err != nil {
		t.Fatal(err)
	}
	want()
}

func TestLastRun(t *testing.T) {
	s, ctx := open(t), context.Background()
	if at, err := s.LastRun(ctx, JobCleanup); err != nil || !at.IsZero() {
		t.Fatalf("never run: %v, %v", at, err)
	}
	for _, at := range []time.Time{t0.Add(time.Hour), t0} {
		if err := s.SetLastRun(ctx, JobCleanup, at); err != nil {
			t.Fatal(err)
		}
		if got, err := s.LastRun(ctx, JobCleanup); err != nil || !got.Equal(at) {
			t.Fatalf("got %v, %v, want %v", got, err, at)
		}
	}
	if at, _ := s.LastRun(ctx, JobFullRescore); !at.IsZero() {
		t.Error("jobs share a time")
	}
}
