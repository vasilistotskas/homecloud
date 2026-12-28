package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/platform/platformtest"
	"github.com/vasilistotskas/homecloud/internal/verify"
)

// verifiedAgent returns an agent whose single fixture photo is verified, and
// that photo's path.
func verifiedAgent(t *testing.T, clock *time.Time) (*Agent, *recordingNotifier, string) {
	t.Helper()
	manifest := fixture(t, false)
	agent, n := newTestAgent(t, manifest, "0", clock)
	if err := agent.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	return agent, n, fixturePhoto(filepath.Dir(manifest))
}

func lastRun(t *testing.T, a *Agent, kind string) ledger.Run {
	t.Helper()
	run, err := a.db.LastFinishedRun(context.Background(), kind)
	if err != nil {
		t.Fatalf("last %s run: %v", kind, err)
	}
	return run
}

func TestScrubPassesAndIsNotDueAgain(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	ctx := context.Background()
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	run := lastRun(t, agent, ScrubRunKind)
	rep, err := ParseScrubReport(run.Detail)
	if err != nil || !*run.OK || rep.Eligible != 1 || rep.Passed != 1 {
		t.Fatalf("scrub run ok=%v report=%+v, %v", *run.OK, rep, err)
	}

	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if again := lastRun(t, agent, ScrubRunKind); again.ID != run.ID {
		t.Fatalf("scrub ran again after an hour (run %d, was %d)", again.ID, run.ID)
	}
	if st, _ := agent.Hub().Snapshot(); st.Phase != PhaseIdle {
		t.Fatalf("phase after maintenance = %v, want idle", st.Phase)
	}
}

func TestScrubQuarantinesChangedAndMissingFiles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(path string) error
	}{
		{"changed", func(p string) error { return os.WriteFile(p, []byte("bit rot"), 0o600) }},
		{"missing", os.Remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
			agent, n, photo := verifiedAgent(t, &clock)
			ctx := context.Background()
			if err := tc.damage(photo); err != nil {
				t.Fatal(err)
			}
			if err := agent.maintain(ctx); err != nil {
				t.Fatal(err)
			}
			run := lastRun(t, agent, ScrubRunKind)
			rep, err := ParseScrubReport(run.Detail)
			if err != nil || *run.OK || rep.Mismatched != 1 {
				t.Fatalf("scrub run ok=%v report=%+v, %v", *run.OK, rep, err)
			}
			counts, err := agent.db.StateCounts(ctx)
			if err != nil || counts[ledger.StateQuarantined] != 1 {
				t.Fatalf("state counts = %v, %v", counts, err)
			}
			if !slices.Contains(n.titles(), "homecloud: archived files changed on disk") {
				t.Fatalf("alerts = %v, want the scrub alert", n.titles())
			}
		})
	}
}

func TestScrubDoesNothingWithoutTheArchiveVolume(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, photo := verifiedAgent(t, &clock)
	ctx := context.Background()
	agent.checkArchive = func() error { return errors.New("volume not mounted") }
	if err := os.Remove(photo); err != nil {
		t.Fatal(err)
	}
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	run := lastRun(t, agent, ScrubRunKind)
	rep, err := ParseScrubReport(run.Detail)
	if err != nil || *run.OK || rep.Checked != 0 || rep.Error == "" {
		t.Fatalf("scrub run ok=%v report=%+v, %v", *run.OK, rep, err)
	}
	if counts, err := agent.db.StateCounts(ctx); err != nil || counts[ledger.StateQuarantined] != 0 {
		t.Fatalf("state counts = %v, %v; nothing may be quarantined", counts, err)
	}
}

func TestLedgerBackupKeepsNewestSnapshots(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	ctx := context.Background()
	dir := agent.cfg.Backup.Dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(unrelated, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Left by a backup that was interrupted while writing.
	stale := filepath.Join(dir, "homecloud-20261001T000000Z.db.partial")
	if err := os.WriteFile(stale, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}

	for range 3 {
		if err := agent.maintain(ctx); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(25 * time.Hour)
	}
	run := lastRun(t, agent, LedgerBackupRunKind)
	rep, err := ParseLedgerBackupReport(run.Detail)
	if err != nil || !*run.OK || rep.Pruned != 1 || rep.SizeBytes == 0 {
		t.Fatalf("backup run ok=%v report=%+v, %v", *run.OK, rep, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"homecloud-20261007T040000Z.db", "homecloud-20261008T050000Z.db", "notes.txt"}
	if !slices.Equal(names, want) {
		t.Fatalf("backup dir = %v, want %v", names, want)
	}

	snap, err := ledger.Open(ctx, rep.File)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	if counts, err := snap.StateCounts(ctx); err != nil || counts[ledger.StateVerified] != 1 {
		t.Fatalf("snapshot state counts = %v, %v", counts, err)
	}
}

func TestScrubThatCouldNotRunIsRetriedNextCycle(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	ctx := context.Background()
	agent.checkArchive = func() error { return errors.New("volume not mounted") }
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	failed := lastRun(t, agent, ScrubRunKind)

	agent.checkArchive = func() error { return nil }
	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	retried := lastRun(t, agent, ScrubRunKind)
	if retried.ID == failed.ID || !*retried.OK {
		t.Fatalf("scrub after a failed run: id %d (failed %d), ok=%v; want a successful retry next cycle", retried.ID, failed.ID, *retried.OK)
	}
}

func TestScrubDriveFileStaysInTheDriveFolder(t *testing.T) {
	root := t.TempDir()
	for _, local := range []string{"../homecloud.db", "/etc/passwd", "iCloud Drive/../../homecloud.db"} {
		err := scrubDriveFile(root, ledger.DriveFile{LocalPath: local, Size: 1, SHA256: "00"})
		if err == nil || errors.Is(err, verify.ErrMismatch) || !strings.Contains(err.Error(), "not inside") {
			t.Errorf("%s: %v", local, err)
		}
	}
}

// A file the drive no longer gives back alerts and leaves the safe-to-delete
// list, although an earlier scrub read it; it returns once it is read again.
func TestScrubUnreadableFile(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, n, photo := verifiedAgent(t, &clock)
	ctx := context.Background()
	const title = "homecloud: archived files could not be read"
	scrubAgain := func() []string {
		clock = clock.Add(agent.cfg.Schedule.ScrubInterval.Std())
		if err := agent.checkStorage(ctx); err != nil {
			t.Fatal(err)
		}
		if err := agent.maintain(ctx); err != nil {
			t.Fatal(err)
		}
		return readSafeToDelete(t, agent)
	}
	if got := scrubAgain(); !slices.Equal(got, []string{"A1"}) || slices.Contains(n.titles(), title) {
		t.Fatalf("readable: listed %q, alerts %q", got, n.titles())
	}
	restore := platformtest.Unreadable(t, photo)
	if got := scrubAgain(); len(got) != 0 || !slices.Contains(n.titles(), title) {
		t.Fatalf("unreadable: listed %q, alerts %q", got, n.titles())
	}
	if counts, err := agent.db.StateCounts(ctx); err != nil || counts[ledger.StateQuarantined] != 0 {
		t.Fatalf("states %v, %v: a file that cannot be read is not known to be damaged", counts, err)
	}
	restore()
	if got := scrubAgain(); !slices.Equal(got, []string{"A1"}) {
		t.Fatalf("readable again: listed %q", got)
	}
}

// Without [iphone_backup] nothing is checked and nobody is asked for a backup.
func TestNoIPhoneBackupCheckWithoutItsSection(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, n, _ := verifiedAgent(t, &clock)
	agent.cfg.IPhoneBackup = config.IPhoneBackup{}
	if err := agent.maintain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if run, err := agent.db.LastFinishedRun(t.Context(), IPhoneBackupRunKind); !errors.Is(err, ledger.ErrNotFound) {
		t.Fatalf("iPhone backup run: %+v, %v", run, err)
	}
	if got := n.titles(); slices.Contains(got, "homecloud: no iPhone backup yet") {
		t.Fatalf("alerts %q", got)
	}
	lastRun(t, agent, LedgerBackupRunKind) // the other jobs still run
}

// No job writes to a drive that is not the archive.
func TestMaintenanceLeavesAnotherDriveAlone(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	agent.cfg.IPhoneBackup.Keep = 1
	other := t.TempDir()
	agent.cfg.Storage.Root = other
	agent.checkArchive = func() error { return errors.New("another drive") }
	if err := agent.maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{IPhoneBackupRunKind, LedgerBackupRunKind} {
		if run := lastRun(t, agent, kind); *run.OK || !strings.Contains(run.Detail, "another drive") {
			t.Errorf("%s run: ok=%v %s", kind, *run.OK, run.Detail)
		}
	}
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 0 {
		t.Fatalf("written to the other drive: %v, %v", entries, err)
	}
}
