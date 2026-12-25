package ledger

import (
	"context"
	"testing"
	"time"
)

func TestIPhoneBackupRecordsAndStateEvents(t *testing.T) {
	db, _ := openTemp(t)
	ctx := context.Background()
	judged := t0.Add(-time.Hour)
	rec := IPhoneBackupRecord{
		Folder: `C:\Backups\UDID-A`, UDID: "UDID-A", DeviceName: "iPhone", State: "ok",
		BaselineBytes: 1000, JudgedCompletedAt: &judged, LastFullReadAt: &t0, UnreadableFiles: 2,
	}
	for i, state := range []string{"ok", "ok", "stale"} {
		rec.State = state
		if err := db.SaveIPhoneBackup(ctx, rec, []string{"why"}, t0.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	// A second folder with the same UDID is a separate record.
	other := rec
	other.Folder = `D:\Copy\UDID-A`
	if err := db.SaveIPhoneBackup(ctx, other, nil, t0); err != nil {
		t.Fatal(err)
	}
	recs, err := db.IPhoneBackupRecords(ctx)
	got := recs[rec.Folder]
	if err != nil || len(recs) != 2 || got.State != "stale" || got.BaselineBytes != 1000 || got.UnreadableFiles != 2 ||
		!got.JudgedCompletedAt.Equal(judged) || !got.LastFullReadAt.Equal(t0) {
		t.Fatalf("records = %+v, %v", recs, err)
	}
	events, err := db.Events(ctx, EventQuery{Kinds: []string{EventIPhoneBackupChanged}}, 0, 10)
	if err != nil || len(events) != 3 { // ok, stale, and the other folder's first state
		t.Fatalf("events = %d, %v; want 3", len(events), err)
	}
}
