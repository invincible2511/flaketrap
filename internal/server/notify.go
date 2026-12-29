package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/invincible2511/flaketrap/internal/notify"
	"github.com/invincible2511/flaketrap/internal/score"
	"github.com/invincible2511/flaketrap/internal/store"
)

const (
	// stateNoticeWindow is how old a state change may be and still be
	// announced: long enough to ride out a receiver that is down over a
	// weekend, short enough that enabling notifications on an existing
	// database does not announce its whole history.
	stateNoticeWindow = 3 * 24 * time.Hour
	// sentKeep outlasts every window an event can be raised in, so pruning
	// never causes a repeat.
	sentKeep = 90 * 24 * time.Hour
)

// notifyLoop sends events after each scoring pass. It has its own goroutine
// so a slow receiver never holds up scoring.
func (s *Server) notifyLoop(ctx context.Context, scored <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-scored:
		}
		if err := s.notifyPending(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("notification failed; will retry", "err", err)
		}
	}
}

// notifyPending sends every event that a sink has not received yet. One
// failing sink does not hold back the others; what it missed is retried on
// the next pass. It does nothing while another server is sending.
func (s *Server) notifyPending(ctx context.Context) error {
	if len(s.cfg.Sinks) == 0 {
		return nil
	}
	_, err := s.st.TryLock(ctx, store.LockNotify, func(st *store.Store) error {
		events, err := s.events(ctx)
		if err != nil {
			return err
		}
		var errs []error
		for _, sink := range s.cfg.Sinks {
			if err := s.deliver(ctx, st, sink, events); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", sink.Name(), err))
			}
		}
		return errors.Join(errs...)
	})
	return err
}

// deliver sends the events that sink has not received. st holds LockNotify.
func (s *Server) deliver(ctx context.Context, st *store.Store, sink notify.Sink, events []notify.Event) error {
	// Send nothing more until earlier deliveries are on record; otherwise a
	// full disk would repeat the same message on every pass.
	if ids := s.unrecorded[sink.Name()]; len(ids) > 0 {
		if err := s.st.MarkSent(ctx, sink.Name(), ids, s.cfg.Now()); err != nil {
			return err
		}
		delete(s.unrecorded, sink.Name())
	}
	sent, err := s.st.Sent(ctx, sink.Name(), eventIDs(events))
	if err != nil {
		return err
	}
	events = slices.DeleteFunc(slices.Clone(events), func(e notify.Event) bool { return sent[e.ID] })
	var errs []error
	rejected := 0
	queue := slices.Collect(slices.Chunk(events, sink.MaxBatch()))
	for len(queue) > 0 {
		batch := queue[0]
		queue = queue[1:]
		// Without the lock another server may be sending the same events.
		if err := st.Held(ctx); err != nil {
			errs = append(errs, err)
			break
		}
		if err := sink.Send(ctx, batch); err != nil {
			s.metrics.notifyErrors.Add(1)
			errs = append(errs, err)
			if !errors.Is(err, notify.ErrRejected) {
				break
			}
			// Halve the batch to deliver what surrounds the event the
			// receiver refuses. One that refuses everything is misconfigured.
			if rejected++; rejected == maxRejected {
				break
			}
			if n := len(batch) / 2; n > 0 {
				queue = slices.Insert(queue, 0, batch[:n], batch[n:])
			}
			continue
		}
		s.metrics.notified.Add(int64(len(batch)))
		ids := eventIDs(batch)
		// Recorded even during shutdown: the receiver already has them.
		if err := s.st.MarkSent(context.WithoutCancel(ctx), sink.Name(), ids, s.cfg.Now()); err != nil {
			s.unrecorded[sink.Name()] = ids
			errs = append(errs, err)
			break
		}
	}
	return errors.Join(errs...)
}

// maxRejected bounds refused requests to one sink in a pass: enough to
// isolate two bad events in a batch of 1000.
const maxRejected = 20

func eventIDs(events []notify.Event) []string {
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	return ids
}

// eventOrder ranks event types, most important first.
var eventOrder = []string{notify.AutoQuarantineCap, notify.QuarantineBroken, notify.TestBroken, notify.QuarantineExpiring, notify.TestFlaky, notify.QuarantineEnded}

// events lists everything worth announcing now, sent or not, most important
// first.
func (s *Server) events(ctx context.Context) ([]notify.Event, error) {
	now := s.cfg.Now()
	states, err := s.st.StateNotices(ctx, now.Add(-stateNoticeWindow), now)
	if err != nil {
		return nil, err
	}
	var out []notify.Event
	for _, n := range states {
		quarantined := !n.QuarantinedAt.IsZero()
		typ := notify.TestFlaky
		switch {
		case n.State == score.Broken && quarantined:
			typ = notify.QuarantineBroken
		case n.State == score.Broken:
			typ = notify.TestBroken
		case quarantined && n.QuarantinedAt.Before(n.Since):
			// Someone already knows. A test auto-quarantined because it
			// just became FLAKY is still news.
			continue
		}
		e := s.event(typ, n)
		// Not the type: quarantining a test after its BROKEN event went out
		// must not announce the same failure again.
		e.ID = notify.EventID("state", strconv.FormatInt(n.TestID, 10), n.Variant, string(n.State), millis(n.Since))
		out = append(out, e)
	}
	ended, err := s.st.EndedNotices(ctx, now.Add(-stateNoticeWindow))
	if err != nil {
		return nil, err
	}
	for _, n := range ended {
		e := s.event(notify.QuarantineEnded, n)
		e.ID = notify.EventID("ended", strconv.FormatInt(n.TestID, 10), millis(n.Since))
		out = append(out, e)
	}
	if s.cfg.RemindBefore > 0 {
		expiring, err := s.st.ExpiringNotices(ctx, now, now.Add(s.cfg.RemindBefore))
		if err != nil {
			return nil, err
		}
		for _, n := range expiring {
			e := s.event(notify.QuarantineExpiring, n)
			e.ID = notify.EventID("expiring", strconv.FormatInt(n.TestID, 10), millis(n.ExpiresAt))
			out = append(out, e)
		}
	}
	// One announcement per suite and calendar week. The Unix epoch was a
	// Thursday, so three days are added to start weeks on Monday.
	week := strconv.FormatInt((now.Unix()/86400+3)/7, 10)
	var overLimit []store.SuiteRef
	if s.cfg.AutoQuarantine {
		if overLimit, err = s.st.OverLimitSuites(ctx); err != nil {
			return nil, err
		}
	}
	for _, ref := range overLimit {
		out = append(out, notify.Event{
			ID:   notify.EventID("cap", ref.Repo, ref.Suite, week),
			Type: notify.AutoQuarantineCap, Repo: clip(ref.Repo), Suite: clip(ref.Suite), URL: s.publicURL("/"),
		})
	}
	slices.SortStableFunc(out, func(a, b notify.Event) int {
		return slices.Index(eventOrder, a.Type) - slices.Index(eventOrder, b.Type)
	})
	return out, nil
}

func (s *Server) event(typ string, n store.Notice) notify.Event {
	return notify.Event{
		Type: typ, Repo: clip(n.Repo), Suite: clip(n.Suite), TestID: n.TestID, Test: clip(n.Key), Variant: clip(n.Variant),
		State: string(n.State), Since: n.Since, Owner: clip(n.Owner), Reason: clip(n.Reason), ExpiresAt: n.ExpiresAt,
		URL: s.publicURL(fmt.Sprintf("/tests/%d", n.TestID)),
	}
}

// clip bounds text from reports, which has no length limit; receivers
// identify a test by its test_id.
func clip(v string) string { return notify.Clip(v, 1000) }

func (s *Server) publicURL(path string) string {
	if s.cfg.PublicURL == "" {
		return ""
	}
	return strings.TrimRight(s.cfg.PublicURL, "/") + path
}

func millis(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }
