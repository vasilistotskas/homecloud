package ledger

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestAlertThrottleSurvivesReopening(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ledger.db")
	ctx := context.Background()
	open := func() *DB {
		t.Helper()
		db, err := Open(ctx, file)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := open()
	if due, err := db.AlertDue(ctx, "k", 24*time.Hour, t0); err != nil || !due {
		t.Fatalf("first alert: %v, %v", due, err)
	}
	if due, err := db.AlertDue(ctx, "k", 24*time.Hour, t0); err != nil || !due {
		t.Fatalf("still due while it was not sent: %v, %v", due, err)
	}
	if err := db.RecordAlertSent(ctx, "k", t0); err != nil {
		t.Fatal(err)
	}
	if due, err := db.AlertDue(ctx, "k", 24*time.Hour, t0.Add(-time.Hour)); err != nil || !due {
		t.Fatalf("after the clock was set back: %v, %v", due, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// After a restart the alert is still throttled, then due a day later.
	db = open()
	t.Cleanup(func() { _ = db.Close() })
	if due, err := db.AlertDue(ctx, "k", 24*time.Hour, t0.Add(time.Hour)); err != nil || due {
		t.Fatalf("after reopening: %v, %v", due, err)
	}
	if due, err := db.AlertDue(ctx, "k", 24*time.Hour, t0.Add(25*time.Hour)); err != nil || !due {
		t.Fatalf("a day later: %v, %v", due, err)
	}
}

func TestClearedAlertIsDueAgain(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	if err := db.RecordAlertSent(ctx, "k", t0); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.ClearAlert(ctx, "k"), db.ClearAlert(ctx, "never sent")); err != nil {
		t.Fatal(err)
	}
	if due, err := db.AlertDue(ctx, "k", 24*time.Hour, t0); err != nil || !due {
		t.Fatalf("due %v, %v", due, err)
	}
}

func TestAlertOutbox(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	for i := range maxQueuedAlerts + 2 {
		a := QueuedAlert{QueuedAt: t0.Add(time.Duration(i) * time.Minute), Title: fmt.Sprint("t", i), Body: "b", Priority: 5}
		if i == 2 {
			a.Tags = []string{"rotating_light", "key"}
		}
		if err := db.QueueAlert(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.QueuedAlerts(ctx)
	if err != nil || len(got) != maxQueuedAlerts {
		t.Fatalf("%d waiting, %v; want the newest %d", len(got), err, maxQueuedAlerts)
	}
	want := QueuedAlert{ID: got[0].ID, QueuedAt: t0.Add(2 * time.Minute), Title: "t2", Body: "b", Priority: 5, Tags: []string{"rotating_light", "key"}}
	if diff := cmp.Diff(want, got[0]); diff != "" {
		t.Fatalf("oldest kept (-want +got):\n%s", diff)
	}
	if err := db.DropAlert(ctx, got[0].ID); err != nil {
		t.Fatal(err)
	}
	if left, err := db.QueuedAlerts(ctx); err != nil || len(left) != maxQueuedAlerts-1 || left[0].Title != "t3" {
		t.Fatalf("after one was sent: %d waiting, first %q, %v", len(left), left[0].Title, err)
	}
}
