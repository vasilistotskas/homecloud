package app

import (
	"context"
	"encoding/csv"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the test loads Europe/Athens wherever it runs

	"github.com/google/go-cmp/cmp"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/export"
	"github.com/vasilistotskas/homecloud/internal/health"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/policy"
)

type archivedAssets []ledger.ArchivedAsset

// safeLedger is a ledger of assets with these off-site runs, oldest first.
type safeLedger struct {
	archivedAssets
	runs []ledger.Run
}

func (l safeLedger) last(match func(ledger.Run) bool) (ledger.Run, error) {
	for _, r := range slices.Backward(l.runs) {
		if match(r) {
			return r, nil
		}
	}
	return ledger.Run{}, ledger.ErrNotFound
}

func (l safeLedger) LastOKRun(context.Context, string) (ledger.Run, error) {
	return l.last(func(r ledger.Run) bool { return r.OK != nil && *r.OK })
}

func (l safeLedger) LastCompletedRun(context.Context, string) (ledger.Run, error) {
	return l.last(func(r ledger.Run) bool { return !strings.Contains(r.Detail, `"error"`) })
}

func (l safeLedger) FirstRun(context.Context, string) (ledger.Run, error) {
	return l.last(func(r ledger.Run) bool { return r.ID == l.runs[0].ID })
}

// safeConfig is a configuration with a minimum age of a year and no off-site copy.
func safeConfig() *config.Config {
	cfg := &config.Config{}
	cfg.SafeToDelete.MinAge = config.Duration(365 * 24 * time.Hour)
	cfg.SafeToDelete.HealthMaxAge = config.Duration(24 * time.Hour)
	return cfg
}

func (s archivedAssets) EachArchivedAsset(_ context.Context, fn func(ledger.ArchivedAsset) error) error {
	for _, a := range s {
		if err := fn(a); err != nil {
			return err
		}
	}
	return nil
}

// archivedPhoto is a photo verified at verified and scrubbed a week later,
// taken at taken and added to iCloud at added, its file size bytes.
func archivedPhoto(id string, taken, added, verified time.Time, bytes int64) ledger.ArchivedAsset {
	scrubbed := verified.Add(7 * 24 * time.Hour)
	return ledger.ArchivedAsset{
		LibraryAsset: ledger.LibraryAsset{
			Library: "PrimarySync", AssetID: id, Kind: ledger.KindPhoto, State: ledger.StateVerified, CreatedAt: &taken,
		},
		AddedAt: &added,
		Renditions: []ledger.RenditionEvidence{{
			Version: ledger.VersionOriginal, MediaType: "photo", SizeBytes: bytes,
			Passed: map[ledger.Tier]time.Time{ledger.TierContent: verified}, ConfirmedAt: &scrubbed,
		}},
	}
}

func TestBuildSafeToDelete(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	verified := now.Add(-30 * 24 * time.Hour)
	old := now.Add(-2 * 365 * 24 * time.Hour)
	// 22:30 UTC on 31 March is already April in Athens (UTC+3).
	lateMarch := time.Date(2024, 3, 31, 22, 30, 0, 0, time.UTC)
	quarantined := archivedPhoto("Q", old, old, verified, 1)
	quarantined.State = ledger.StateQuarantined
	unscrubbed := archivedPhoto("U", old, old, verified, 1)
	unscrubbed.Renditions[0].ConfirmedAt = &verified
	db := archivedAssets{
		archivedPhoto("A", time.Date(2024, 5, 2, 9, 0, 0, 0, time.UTC), old, verified, 300),
		archivedPhoto("B", lateMarch, old, verified, 200),
		archivedPhoto("C", time.Date(2024, 3, 3, 9, 0, 0, 0, time.UTC), old, verified, 100),
		archivedPhoto("R", old, now.Add(-time.Hour), verified, 1),
		quarantined, unscrubbed,
	}
	ok := health.Report{State: health.StateOK, CheckedAt: now}

	r, err := BuildSafeToDelete(context.Background(), safeLedger{archivedAssets: db}, safeConfig(), ok, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, a := range r.Items {
		ids = append(ids, a.AssetID)
	}
	if r.Withheld != "" || !slices.Equal(ids, []string{"A", "B", "C"}) || r.Bytes() != 600 {
		t.Fatalf("report = withheld %q, items %v, %d bytes", r.Withheld, ids, r.Bytes())
	}
	wantCounts := map[policy.Verdict]int{policy.Eligible: 3, policy.TooRecent: 1, policy.NotVerified: 1, policy.AwaitingScrub: 1}
	if diff := cmp.Diff(wantCounts, r.Counts); diff != "" {
		t.Errorf("counts (-want +got):\n%s", diff)
	}

	athens, err := time.LoadLocation("Europe/Athens")
	if err != nil {
		t.Fatal(err)
	}
	want := []MonthTotal{
		{Year: 2024, Month: time.May, Assets: 1, Bytes: 300},
		{Year: 2024, Month: time.April, Assets: 1, Bytes: 200},
		{Year: 2024, Month: time.March, Assets: 1, Bytes: 100},
	}
	if diff := cmp.Diff(want, r.Months(athens)); diff != "" {
		t.Errorf("months in Athens (-want +got):\n%s", diff)
	}
	want = []MonthTotal{{Year: 2024, Month: time.May, Assets: 1, Bytes: 300}, {Year: 2024, Month: time.March, Assets: 2, Bytes: 300}}
	if diff := cmp.Diff(want, r.Months(time.UTC)); diff != "" {
		t.Errorf("months in UTC (-want +got):\n%s", diff)
	}

	undated := archivedPhoto("D", old, old, verified, 5)
	undated.CreatedAt = nil
	r, err = BuildSafeToDelete(context.Background(), safeLedger{archivedAssets: archivedAssets{db[0], undated}}, safeConfig(), ok, now)
	if err != nil {
		t.Fatal(err)
	}
	want = []MonthTotal{{Year: 2024, Month: time.May, Assets: 1, Bytes: 300}, {Assets: 1, Bytes: 5}}
	if diff := cmp.Diff(want, r.Months(time.UTC)); diff != "" {
		t.Errorf("months with an undated item (-want +got):\n%s", diff)
	}
}

func TestSafeToDeleteWithheldUnlessStorageHealthy(t *testing.T) {
	now := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * 365 * 24 * time.Hour)
	db := archivedAssets{archivedPhoto("A", old, old, now.Add(-30*24*time.Hour), 1)}
	for _, tc := range []struct {
		name     string
		storage  health.Report
		withheld string
	}{
		{"not checked yet", health.Report{}, "the archive drive's health has not been checked since the agent started"},
		{
			"warning",
			health.Report{State: health.StateWarning, Reasons: []string{"nvme0: 2 media errors"}},
			"the archive drive's health is warning: nvme0: 2 media errors",
		},
		{
			"unreadable",
			health.Report{State: health.StateUnavailable, Reasons: []string{"no drive found under the archive"}},
			"the archive drive's health is unavailable: no drive found under the archive",
		},
		{
			"checked too long ago",
			health.Report{State: health.StateOK, CheckedAt: now.Add(-25 * time.Hour)},
			"the archive drive's health was last checked at 2026-10-09T11:00:00Z",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := BuildSafeToDelete(context.Background(), safeLedger{archivedAssets: db}, safeConfig(), tc.storage, now)
			if err != nil {
				t.Fatal(err)
			}
			if r.Withheld != tc.withheld || len(r.Items) != 0 || r.Counts[policy.Eligible] != 1 {
				t.Fatalf("report = withheld %q, %d items, counts %v", r.Withheld, len(r.Items), r.Counts)
			}
		})
	}
}

// With an off-site copy configured, the list needs one that is complete,
// undamaged and recent, and only items it holds are on it.
func TestSafeToDeleteNeedsTheOffsiteCopy(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * 365 * 24 * time.Hour)
	run := func(id int64, ago time.Duration, ok bool, detail string) ledger.Run {
		end := now.Add(-ago)
		return ledger.Run{ID: id, StartedAt: end.Add(-time.Hour), FinishedAt: &end, OK: &ok, Detail: detail}
	}
	good := run(1, 2*time.Hour, true, `{"outcome":"ok"}`)
	inCopy := archivedPhoto("IN", old, old, good.StartedAt.Add(-time.Second), 1)
	during := archivedPhoto("DURING", old, old, good.StartedAt, 1)
	for _, a := range []*ledger.ArchivedAsset{&inCopy, &during} {
		scrubbed := now.Add(-time.Minute)
		a.Renditions[0].ConfirmedAt = &scrubbed
	}
	cfg := safeConfig()
	cfg.Offsite.Repository = "rclone:x:y"
	cfg.Offsite.StaleAfter = config.Duration(72 * time.Hour)
	for _, tc := range []struct {
		name     string
		runs     []ledger.Run
		withheld string
		listed   []string
	}{
		{"current", []ledger.Run{good}, "", []string{"IN"}},
		{"never completed", nil, "the off-site copy has not been completed and checked yet", nil},
		{"only failed", []ledger.Run{run(1, time.Hour, false, `{"error":"x"}`)}, "the off-site copy has not been completed and checked yet", nil},
		{"damaged since", []ledger.Run{good, run(2, time.Hour, false, `{"outcome":"damaged"}`)}, "the last check of the off-site copy found a problem", nil},
		{"failed since, still recent", []ledger.Run{good, run(2, time.Hour, false, `{"error":"no network"}`)}, "", []string{"IN"}},
		{"good again after damage", []ledger.Run{run(0, 9*time.Hour, false, `{"outcome":"damaged"}`), good}, "", []string{"IN"}},
		{"out of date", []ledger.Run{run(1, 72*time.Hour, true, `{"outcome":"ok"}`)}, "the off-site copy is out of date", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := safeLedger{archivedAssets{inCopy, during}, tc.runs}
			r, err := BuildSafeToDelete(context.Background(), db, cfg, health.Report{State: health.StateOK, CheckedAt: now}, now)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, a := range r.Items {
				ids = append(ids, a.AssetID)
			}
			if r.Withheld != tc.withheld || !slices.Equal(ids, tc.listed) || !r.Offsite {
				t.Fatalf("withheld %q, listed %q, off-site %v; want %q, %q", r.Withheld, ids, r.Offsite, tc.withheld, tc.listed)
			}
		})
	}
}

// readSafeToDelete returns the asset ids safe-to-delete.csv lists.
func readSafeToDelete(t *testing.T, a *Agent) []string {
	t.Helper()
	f, err := os.Open(filepath.Join(a.cfg.Storage.Root, export.SafeToDeleteFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, row := range rows[1:] {
		ids = append(ids, row[slices.Index(rows[0], "asset_id")])
	}
	return ids
}

// A scrub that finds a damaged file takes it off the CSV at once, not at the
// next cycle.
func TestScrubTakesDamagedItemsOffTheList(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, photo := verifiedAgent(t, &clock)
	ctx := context.Background()
	for _, step := range []struct {
		damage bool
		want   []string
	}{{false, []string{"A1"}}, {true, []string{}}} {
		if step.damage {
			if err := os.WriteFile(photo, []byte("bit rot"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		clock = clock.Add(agent.cfg.Schedule.ScrubInterval.Std())
		// The clock moved past the last storage check; a cycle makes one.
		if err := agent.checkStorage(ctx); err != nil {
			t.Fatal(err)
		}
		if err := agent.maintain(ctx); err != nil {
			t.Fatal(err)
		}
		if got := readSafeToDelete(t, agent); !slices.Equal(got, step.want) {
			t.Fatalf("damaged %v: listed %q, want %q", step.damage, got, step.want)
		}
	}
}

// A cycle that cannot read kei's manifest still checks the drive, so the list
// does not live on an old reading.
func TestFailedIngestStillChecksTheDrive(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	ctx := context.Background()
	broken := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(broken, []byte("not a manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMECLOUD_FAKE_KEI_MANIFEST", broken)
	agent.readDrive = func(context.Context, platform.Drive) (platform.DriveHealth, error) {
		return platform.DriveHealth{Protocol: "NVMe", Warnings: []string{"spare"}}, nil
	}
	clock = clock.Add(time.Hour)
	if err := agent.Cycle(ctx); err == nil {
		t.Fatal("the cycle did not report the broken manifest")
	}
	if st, _ := agent.hub.Snapshot(); st.Storage.State != health.StateFailing || !st.Storage.CheckedAt.Equal(clock) {
		t.Fatalf("storage %+v; want the drive checked at %s", st.Storage, clock)
	}
}

// Nothing stays "safe" on the last reading of a drive that is gone.
func TestMissingArchiveWithholdsTheList(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	agent.checkArchive = func() error { return errors.New("not there") }
	if err := agent.Cycle(context.Background()); err == nil {
		t.Fatal("a cycle ran without the archive")
	}
	st, _ := agent.hub.Snapshot()
	r, err := BuildSafeToDelete(context.Background(), agent.db, agent.cfg, st.Storage, clock)
	if want := "the archive drive's health is unavailable: the archive drive is not available"; err != nil || r.Withheld != want {
		t.Fatalf("withheld %q, %v; want %q", r.Withheld, err, want)
	}
}

func TestCycleExportsSafeToDelete(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, _, _ := verifiedAgent(t, &clock)
	ctx := context.Background()
	if got := readSafeToDelete(t, agent); len(got) != 0 {
		t.Fatalf("listed before any scrub: %v", got)
	}

	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readSafeToDelete(t, agent); !slices.Equal(got, []string{"A1"}) {
		t.Fatalf("listed after the scrub: %v, want A1", got)
	}

	agent.readDrive = func(context.Context, platform.Drive) (platform.DriveHealth, error) {
		return platform.DriveHealth{Protocol: "NVMe", Warnings: []string{"spare"}}, nil
	}
	if err := agent.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readSafeToDelete(t, agent); len(got) != 0 {
		t.Fatalf("listed while a drive is failing: %v", got)
	}
}
