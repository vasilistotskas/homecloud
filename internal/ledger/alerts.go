package ledger

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
)

// QueuedAlert is an alert that waits to be sent.
type QueuedAlert struct {
	ID          int64
	QueuedAt    time.Time
	Title, Body string
	Priority    int
	Tags        []string
}

// maxQueuedAlerts bounds the outbox: with a notification server that is never
// reached, the oldest alerts give way. The events they are about stay in the
// ledger.
const maxQueuedAlerts = 100

// QueueAlert keeps a until DropAlert.
func (db *DB) QueueAlert(ctx context.Context, a QueuedAlert) (err error) {
	tags, err := json.Marshal(a.Tags)
	if err != nil {
		return fmt.Errorf("queue alert: %w", err)
	}
	tx, err := db.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("queue alert: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()
	if _, err = tx.ExecContext(ctx, `INSERT INTO alert_outbox (queued_at, title, body, priority, tags) VALUES (?, ?, ?, ?, ?)`,
		formatTime(a.QueuedAt), a.Title, a.Body, a.Priority, string(tags)); err != nil {
		return fmt.Errorf("queue alert: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM alert_outbox WHERE id NOT IN
		(SELECT id FROM alert_outbox ORDER BY id DESC LIMIT ?)`, maxQueuedAlerts); err != nil {
		return fmt.Errorf("queue alert: drop the oldest: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("queue alert: commit: %w", err)
	}
	return nil
}

// QueuedAlerts returns the alerts that wait to be sent, oldest first.
func (db *DB) QueuedAlerts(ctx context.Context) (_ []QueuedAlert, err error) {
	rows, err := db.r.QueryContext(ctx, `SELECT id, queued_at, title, body, priority, tags FROM alert_outbox ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("queued alerts: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var out []QueuedAlert
	for rows.Next() {
		var a QueuedAlert
		var queued, tags string
		if err = rows.Scan(&a.ID, &queued, &a.Title, &a.Body, &a.Priority, &tags); err != nil {
			return nil, fmt.Errorf("scan queued alert: %w", err)
		}
		if a.QueuedAt, err = parseTime(queued); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(tags), &a.Tags); err != nil {
			return nil, fmt.Errorf("tags of queued alert %d: %w", a.ID, err)
		}
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queued alerts: %w", err)
	}
	return out, nil
}

// DropAlert forgets the queued alert id: it was sent, or never can be.
func (db *DB) DropAlert(ctx context.Context, id int64) error {
	if _, err := db.w.ExecContext(ctx, `DELETE FROM alert_outbox WHERE id = ?`, id); err != nil {
		return fmt.Errorf("drop queued alert %d: %w", id, err)
	}
	return nil
}

// AlertDue reports whether the throttled alert key may be sent now: never
// sent, last sent at least every ago, or last sent in the future (the clock
// was set back). RecordAlertSent records it once it is out.
func (db *DB) AlertDue(ctx context.Context, key string, every time.Duration, now time.Time) (bool, error) {
	var sent string
	switch err := db.r.QueryRowContext(ctx, `SELECT sent_at FROM alert_throttle WHERE key = ?`, key).Scan(&sent); {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("alert throttle %s: %w", key, err)
	}
	last, err := parseTime(sent)
	if err != nil {
		return false, err
	}
	since := now.Sub(last)
	return since < 0 || since >= every, nil
}

// RecordAlertSent records that the throttled alert key was sent at now.
func (db *DB) RecordAlertSent(ctx context.Context, key string, now time.Time) error {
	if _, err := db.w.ExecContext(ctx, `INSERT INTO alert_throttle (key, sent_at) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET sent_at = excluded.sent_at`, key, formatTime(now)); err != nil {
		return fmt.Errorf("alert throttle %s: %w", key, err)
	}
	return nil
}

// ClearAlert forgets when the throttled alert key was sent: its condition
// ended, so the next time it holds is a new problem.
func (db *DB) ClearAlert(ctx context.Context, key string) error {
	if _, err := db.w.ExecContext(ctx, `DELETE FROM alert_throttle WHERE key = ?`, key); err != nil {
		return fmt.Errorf("clear alert %s: %w", key, err)
	}
	return nil
}
