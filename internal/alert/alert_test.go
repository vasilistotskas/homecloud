package alert

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/notify"
)

var t0 = time.Date(2026, 12, 14, 1, 31, 0, 0, time.UTC)

// server is a notification server that can be out of reach, or refuse one title.
type server struct {
	down    bool
	refuses string
	got     []string
}

func (s *server) Send(_ context.Context, m notify.Msg) error {
	switch {
	case s.down:
		return errors.New("no network")
	case m.Title == s.refuses:
		return fmt.Errorf("%w: HTTP 400", notify.ErrRejected)
	}
	s.got = append(s.got, m.Title+": "+m.Body)
	return nil
}

func (s *server) want(t *testing.T, when string, want ...string) {
	t.Helper()
	if !slices.Equal(s.got, want) {
		t.Fatalf("%s: sent %q, want %q", when, s.got, want)
	}
}

func newAlerts(t *testing.T, clock *time.Time) (*Alerts, *server, *ledger.DB) {
	t.Helper()
	db, err := ledger.Open(context.Background(), filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := &server{}
	return New(db, s, slog.New(slog.DiscardHandler), 24*time.Hour, func() time.Time { return *clock }), s, db
}

func TestLastingRepeatsUntilItEnds(t *testing.T) {
	clock := t0
	a, s, _ := newAlerts(t, &clock)
	ctx := context.Background()
	m := notify.Msg{Title: "drive", Body: "failing"}

	s.down = true
	a.Lasting(ctx, "k", m)
	s.down = false
	clock = clock.Add(time.Hour)
	a.Lasting(ctx, "k", m)
	s.want(t, "the first one was lost", "drive: failing")
	clock = clock.Add(23 * time.Hour)
	a.Lasting(ctx, "k", m)
	s.want(t, "within the period", "drive: failing")
	clock = clock.Add(time.Hour)
	a.Lasting(ctx, "k", m)
	s.want(t, "a period later", "drive: failing", "drive: failing")

	a.Ended(ctx, "k")
	a.Lasting(ctx, "k", m)
	s.want(t, "it came back", "drive: failing", "drive: failing", "drive: failing")
}

// Events lost to the network go out in order once it is back, and say when
// they happened.
func TestEventsWaitUntilSent(t *testing.T) {
	clock := t0
	a, s, db := newAlerts(t, &clock)
	ctx := context.Background()
	s.down = true
	a.Event(ctx, notify.Msg{Title: "one", Body: "1."})
	clock = clock.Add(5 * time.Hour)
	a.Event(ctx, notify.Msg{Title: "two", Body: "2."})
	s.want(t, "no network")

	s.down = false
	clock = clock.Add(5 * time.Minute)
	a.Deliver(ctx)
	want := []string{"one: 1. (This happened at 2026-12-14 01:31 UTC and could not be sent then.)", "two: 2."}
	s.want(t, "network back", want...)
	a.Deliver(ctx)
	s.want(t, "nothing waits", want...)
	if left, err := db.QueuedAlerts(ctx); err != nil || len(left) != 0 {
		t.Fatalf("still queued: %+v, %v", left, err)
	}
}

// A message the server never takes does not hold up the next.
func TestRejectedEventIsDropped(t *testing.T) {
	clock := t0
	a, s, _ := newAlerts(t, &clock)
	s.refuses = "bad"
	a.Event(context.Background(), notify.Msg{Title: "bad", Body: "x"})
	a.Event(context.Background(), notify.Msg{Title: "good", Body: "y"})
	s.want(t, "after a refusal", "good: y")
}

// Without the ledger an alert is still sent.
func TestAlertsWithoutTheLedger(t *testing.T) {
	clock := t0
	a, s, db := newAlerts(t, &clock)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	a.Event(context.Background(), notify.Msg{Title: "event", Body: "x"})
	a.Lasting(context.Background(), "k", notify.Msg{Title: "lasting", Body: "y"})
	s.want(t, "ledger closed", "event: x", "lasting: y")
}
