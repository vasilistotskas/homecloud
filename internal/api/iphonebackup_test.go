package api

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/app"
	"github.com/vasilistotskas/homecloud/internal/archive"
	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/platform/platformtest"
)

// Without [iphone_backup] the overview keeps no verdict of a check made while
// it was set, and announces no next one.
func TestOverviewWithIPhoneBackupsOff(t *testing.T) {
	platformtest.StateDir(t)
	ctx := context.Background()
	t0 := time.Date(2026, 10, 6, 13, 5, 0, 0, time.UTC)
	root := t.TempDir()
	id, err := archive.Init(root, t0)
	if err != nil {
		t.Fatal(err)
	}
	db, err := ledger.Open(ctx, filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	run, err := db.StartRun(ctx, app.IPhoneBackupRunKind, t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(ctx, run, false, app.IPhoneBackupReport{}, t0); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		cfg := &config.Config{
			Storage:  config.Storage{Root: root, ArchiveID: id},
			Schedule: config.Schedule{SyncInterval: config.Duration(time.Hour)},
		}
		if on {
			cfg.IPhoneBackup = config.IPhoneBackup{Dirs: []string{t.TempDir()}, CheckInterval: config.Duration(24 * time.Hour)}
		}
		log := slog.New(slog.DiscardHandler)
		agent := app.NewAgent(cfg, db, log, nil, io.Discard, nil, func() time.Time { return t0 })
		s := &Service{cfg: cfg, db: db, agent: agent, log: log}
		ov, err := s.overview(ctx, app.Status{NextCycleAt: t0.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if got := ov.GetLastIphoneBackup() != nil; got != on {
			t.Errorf("on=%v: last check reported: %v", on, got)
		}
		if got := ov.GetActivity().GetNextIphoneBackupCheckAt() != nil; got != on {
			t.Errorf("on=%v: next check reported: %v", on, got)
		}
		if ov.GetActivity().GetNextScrubAt() == nil {
			t.Errorf("on=%v: the scrub has no next run", on)
		}
	}
}
