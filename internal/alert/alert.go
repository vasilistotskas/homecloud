// Package alert decides when the owner is told of a problem, so that no alert
// is lost and none becomes noise. There are two kinds:
//
//   - Lasting: a condition that holds until something changes (a failing
//     drive, a sign-in that is needed). It is raised at every check that finds
//     it, sent at most once per notify.repeat_every, and Ended when it is over.
//   - Event: something that happened once (a file that no longer matches). It
//     is kept in the ledger until the notification server has taken it.
//
// Titles and bodies name no file, folder, account or device: an ntfy topic is
// readable by anyone who knows its name.
package alert

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/notify"
)

// Notifier delivers one message.
type Notifier interface {
	Send(ctx context.Context, m notify.Msg) error
}

// Ledger remembers what was sent and what waits.
type Ledger interface {
	AlertDue(ctx context.Context, key string, every time.Duration, now time.Time) (bool, error)
	RecordAlertSent(ctx context.Context, key string, now time.Time) error
	ClearAlert(ctx context.Context, key string) error
	QueueAlert(ctx context.Context, a ledger.QueuedAlert) error
	QueuedAlerts(ctx context.Context) ([]ledger.QueuedAlert, error)
	DropAlert(ctx context.Context, id int64) error
}

// Alerts sends the agent's alerts. It is safe for concurrent use.
type Alerts struct {
	db          Ledger
	notifier    Notifier
	log         *slog.Logger
	now         func() time.Time
	repeatEvery time.Duration
	// delivering keeps two callers from sending one queued alert twice.
	delivering sync.Mutex
}

// New returns Alerts that repeat a lasting one every repeatEvery.
func New(db Ledger, n Notifier, log *slog.Logger, repeatEvery time.Duration, now func() time.Time) *Alerts {
	return &Alerts{db: db, notifier: n, log: log, now: now, repeatEvery: repeatEvery}
}

// Lasting tells of the condition key, unless it did within the repeat period.
// Only a message that got out counts, so one lost to the network is sent at
// the next check. When the ledger cannot say, it is sent: a duplicate is
// better than a lost alert.
func (a *Alerts) Lasting(ctx context.Context, key string, m notify.Msg) {
	due, err := a.db.AlertDue(ctx, key, a.repeatEvery, a.now())
	if err != nil {
		a.log.ErrorContext(ctx, "alert throttle unavailable; sending", "key", key, "err", err)
		due = true
	}
	if !due || a.send(ctx, m) != nil {
		return
	}
	if err := a.db.RecordAlertSent(ctx, key, a.now()); err != nil {
		a.log.ErrorContext(ctx, "alert not recorded; it may repeat early", "key", key, "err", err)
	}
}

// Ended forgets the condition key, so that it is told of at once when it
// comes back.
func (a *Alerts) Ended(ctx context.Context, key string) {
	if err := a.db.ClearAlert(ctx, key); err != nil {
		a.log.ErrorContext(ctx, "alert not cleared; it may come late next time", "key", key, "err", err)
	}
}

// Event tells of something that happened now. It is written down before it is
// sent, so neither a lost connection nor a killed agent loses it; Deliver
// sends what is left.
func (a *Alerts) Event(ctx context.Context, m notify.Msg) {
	err := a.db.QueueAlert(ctx, ledger.QueuedAlert{
		QueuedAt: a.now(), Title: m.Title, Body: m.Body, Priority: int(m.Priority), Tags: m.Tags,
	})
	if err != nil {
		a.log.ErrorContext(ctx, "alert not written down; sending it once", "title", m.Title, "err", err)
		_ = a.send(ctx, m) //nolint:errcheck // logged by send, and there is nowhere to keep it
		return
	}
	a.Deliver(ctx)
}

// lateAfter is how old an event is before its message says when it happened.
const lateAfter = 10 * time.Minute

// Deliver sends the events that wait, oldest first. It stops at the first one
// that fails, since the next would fail the same way; the agent calls it
// again every cycle.
func (a *Alerts) Deliver(ctx context.Context) {
	a.delivering.Lock()
	defer a.delivering.Unlock()
	queued, err := a.db.QueuedAlerts(ctx)
	if err != nil {
		a.log.ErrorContext(ctx, "waiting alerts not read", "err", err)
		return
	}
	for _, q := range queued {
		m := notify.Msg{Title: q.Title, Body: q.Body, Priority: notify.Priority(q.Priority), Tags: q.Tags}
		if a.now().Sub(q.QueuedAt) >= lateAfter {
			m.Body += " (This happened at " + q.QueuedAt.UTC().Format("2006-01-02 15:04") + " UTC and could not be sent then.)"
		}
		// A message ntfy never takes must not hold up the ones behind it.
		if err := a.send(ctx, m); err != nil && !errors.Is(err, notify.ErrRejected) {
			return
		}
		if err := a.db.DropAlert(ctx, q.ID); err != nil {
			a.log.ErrorContext(ctx, "sent alert not removed; it may repeat", "title", q.Title, "err", err)
			return
		}
	}
}

func (a *Alerts) send(ctx context.Context, m notify.Msg) error {
	if err := a.notifier.Send(ctx, m); err != nil {
		a.log.ErrorContext(ctx, "alert not sent", "title", m.Title, "err", err)
		return err //nolint:wrapcheck // the notifier's own error, for the caller to classify
	}
	a.log.InfoContext(ctx, "alert sent", "title", m.Title)
	return nil
}
