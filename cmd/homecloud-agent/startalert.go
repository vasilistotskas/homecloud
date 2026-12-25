package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/alert"
	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/platform"
)

// startAlertFile, in the per-user state folder, holds when the last alert
// about a refused start was sent. The ledger, which keeps the times of the
// other alerts, is not open yet when a start is refused.
const startAlertFile = "start-alert"

// startAlert tells the owner that the agent cannot start: every other alert
// comes from the running agent. The service manager tries again within
// minutes, so it repeats only every notify.repeat_every.
type startAlert struct {
	path     string
	every    time.Duration
	notifier alert.Notifier
	now      func() time.Time
}

func newStartAlert(cfg config.Notify, n alert.Notifier) (startAlert, error) {
	dir, err := platform.StateDir()
	if err != nil {
		return startAlert{}, err
	}
	return startAlert{path: filepath.Join(dir, startAlertFile), every: cfg.RepeatEvery.Std(), notifier: n, now: time.Now}, nil
}

// refused sends the alert when it is due and reports whether it did. checks
// are the environment checks that failed; none when something else did. The
// time is recorded only once the alert is out: right after a boot the network
// may not be up, and the next start then tries again.
func (s startAlert) refused(ctx context.Context, checks []string) (bool, error) {
	last, readErr := s.last()
	if since := s.now().Sub(last); readErr == nil && since >= 0 && since < s.every {
		return false, nil
	}
	// Unreadable is due: a duplicate is better than a lost alert.
	cause := "The agent's log says why."
	if len(checks) > 0 {
		cause = "These checks failed: " + strings.Join(checks, ", ") + ". The agent's log has the details."
	}
	if err := s.notifier.Send(ctx, notify.Msg{
		Title:    "homecloud: not running",
		Body:     "homecloud could not start, so nothing is synced, checked or backed up. " + cause,
		Priority: notify.PriorityHigh,
		Tags:     []string{"warning"},
	}); err != nil {
		return false, errors.Join(readErr, err)
	}
	return true, errors.Join(readErr, s.record())
}

// started forgets the last alert, so the next refused start alerts at once.
func (s startAlert) started() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear the start alert: %w", err)
	}
	return nil
}

// last is when the alert was last sent, zero when it was not.
func (s startAlert) last() (time.Time, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the last start alert: %w", err)
	}
	t, err := time.Parse(time.RFC3339, string(data))
	if err != nil {
		return time.Time{}, fmt.Errorf("read the last start alert in %s: %w", s.path, err)
	}
	return t, nil
}

func (s startAlert) record() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("record the start alert: %w", err)
	}
	if err := platform.WriteFile(s.path, []byte(s.now().UTC().Format(time.RFC3339))); err != nil {
		return fmt.Errorf("record the start alert: %w", err)
	}
	return nil
}
