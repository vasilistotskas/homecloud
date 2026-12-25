package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/drive"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/restic"
)

func TestMaintenanceHasOffsiteOnlyWhenConfigured(t *testing.T) {
	cfg := &config.Config{}
	if _, ok := MaintenanceEvery(cfg)[OffsiteRunKind]; ok {
		t.Fatal("an off-site job without [offsite]")
	}
	cfg.Offsite = config.Offsite{Repository: "/srv/restic", Interval: config.Duration(24 * time.Hour)}
	if every := MaintenanceEvery(cfg)[OffsiteRunKind]; every != 24*time.Hour {
		t.Fatalf("off-site every %s, want 24h", every)
	}
}

func TestOffsiteSourcesLeaveOutDerivedAndLiveData(t *testing.T) {
	root := filepath.Join(t.TempDir(), "HomeCloud")
	cfg := &config.Config{Storage: config.Storage{Root: root}, Backup: config.Backup{Dir: filepath.Join(t.TempDir(), "backups")}}
	paths, excludes := OffsiteSources(cfg)
	if !slices.Equal(paths, []string{root, cfg.Backup.Dir}) {
		t.Fatalf("paths = %q", paths)
	}
	for _, want := range []string{
		filepath.Join(root, ".cache"),
		filepath.Join(root, "homecloud.db"), filepath.Join(root, "homecloud.db-wal"), filepath.Join(root, "homecloud.db-shm"),
		filepath.Join(root, "Drive", ".partial"),
		filepath.Join(root, "iPhone backups", ".partial-*"),
	} {
		if !slices.Contains(excludes, want) {
			t.Errorf("excludes %q lack %q", excludes, want)
		}
	}
}

func TestOffsiteSubsetRotates(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, _ := newTestAgent(t, fixture(t, false), "0", &clock)
	agent.cfg.Offsite.ReadParts = 3
	ctx := context.Background()
	record := func(subset string) {
		t.Helper()
		id, err := agent.db.StartRun(ctx, OffsiteRunKind, clock)
		if err != nil {
			t.Fatal(err)
		}
		if err := agent.db.FinishRun(ctx, id, true, OffsiteReport{Outcome: OffsiteOutcomeOK, CheckSubset: subset}, clock); err != nil {
			t.Fatal(err)
		}
	}
	want := func(subset string) {
		t.Helper()
		if got, err := agent.nextOffsiteSubset(ctx); err != nil || got != subset {
			t.Fatalf("next subset = %q, %v; want %q", got, err, subset)
		}
	}
	want("1/3")
	record("1/3")
	want("2/3")
	record("3/3")
	want("1/3")
	record("2/5") // read_parts changed since: start over
	want("1/3")
	// A run that took no snapshot keeps the rotation where it was.
	id, err := agent.db.StartRun(ctx, OffsiteRunKind, clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.db.FinishRun(ctx, id, false, OffsiteReport{Outcome: OffsiteOutcomeIncomplete, Error: "x"}, clock); err != nil {
		t.Fatal(err)
	}
	want("1/3")
}

// offsiteAgent is a test agent with one verified photo, one archived iCloud
// Drive file and [offsite] set to a new repository behind rclone's local
// backend, using the restic and rclone the environment names.
func offsiteAgent(t *testing.T, clock *time.Time) (*Agent, *recordingNotifier, restic.Repo) {
	t.Helper()
	resticBin, rcloneBin := os.Getenv("HOMECLOUD_TEST_RESTIC"), os.Getenv("HOMECLOUD_TEST_RCLONE")
	if resticBin == "" || rcloneBin == "" {
		t.Skip("set HOMECLOUD_TEST_RESTIC and HOMECLOUD_TEST_RCLONE to the restic and rclone binaries")
	}
	agent, n, _ := verifiedAgent(t, clock)
	dir := t.TempDir()
	conf := filepath.Join(dir, restic.RcloneConfigFile)
	if err := os.WriteFile(conf, []byte("[local]\ntype = local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := restic.Repo{
		Binary: resticBin, Rclone: rcloneBin, RcloneConfig: conf,
		PasswordFile: filepath.Join(dir, restic.PasswordFile), CacheDir: filepath.Join(dir, "cache"),
		Repository: "rclone:local:" + filepath.ToSlash(filepath.Join(dir, "repo")),
	}
	if _, err := restic.NewPassword(repo.PasswordFile); err != nil {
		t.Fatal(err)
	}
	agent.cfg.Offsite = config.Offsite{
		Repository: repo.Repository, ResticBinary: resticBin, ResticVersion: "0.20.0",
		RcloneBinary: rcloneBin, RcloneVersion: "1.76.1",
		Interval: config.Duration(24 * time.Hour), MaxDuration: config.Duration(time.Hour),
		ReadParts: 2, SampleFiles: 5, StaleAfter: config.Duration(72 * time.Hour),
	}
	agent.offsiteRepo = func() (restic.Repo, error) { return repo, nil }

	content := []byte("an iCloud Drive document")
	rel := "iCloud Drive/Notes [2026].txt"
	path := filepath.Join(agent.cfg.Storage.Root, drive.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	if err := agent.db.RecordDriveFile(context.Background(), ledger.DriveFile{
		DriveWSID: "FILE::doc", ICloudPath: rel, LocalPath: rel, Etag: "e1", Size: int64(len(content)),
		SHA256: hex.EncodeToString(sum[:]),
	}, "", *clock); err != nil {
		t.Fatal(err)
	}
	return agent, n, repo
}

func TestOffsiteCopiesChecksAndSamples(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	ctx := context.Background()

	// No repository yet: the owner is told to create it.
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	rep := offsiteReport(t, agent)
	if rep.Outcome != OffsiteOutcomeNoRepository || !slices.Contains(n.titles(), "homecloud: off-site copy failed") {
		t.Fatalf("without a repository: %+v, alerts %q", rep, n.titles())
	}

	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	run := lastRun(t, agent, OffsiteRunKind)
	rep = offsiteReport(t, agent)
	if !*run.OK || rep.Outcome != OffsiteOutcomeOK || rep.SnapshotID == "" || rep.CheckSubset != "1/2" ||
		rep.Sample.Checked != 2 || rep.Sample.Matched != 2 || rep.FilesNew == 0 {
		t.Fatalf("first copy: ok=%v %+v", *run.OK, rep)
	}
	// Both files were checked, so the next sample starts with neither.
	if photos, err := agent.db.OffsitePhotos(ctx, 1); err != nil || len(photos) != 1 {
		t.Fatalf("photos sample: %v %v", photos, err)
	}

	// Not due again within offsite.interval.
	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if again := lastRun(t, agent, OffsiteRunKind); again.ID != run.ID {
		t.Fatal("the off-site copy ran again within its interval")
	}

	// A day later the next part is read back. The archive is unchanged; the
	// new ledger backup and the rewritten exports are what is uploaded.
	clock = clock.Add(24 * time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	rep = offsiteReport(t, agent)
	if rep.Outcome != OffsiteOutcomeOK || rep.FilesNew+rep.FilesChanged > 2 || rep.CheckSubset != "2/2" {
		t.Fatalf("second copy: %+v", rep)
	}
}

func TestOffsiteReportsMismatches(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	// The ledger now expects other bytes for the Drive file than the
	// snapshot holds. The scrub, which would also notice, is not due again
	// for a week; the off-site copy is due in a day.
	files, err := agent.db.DriveFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f := files["FILE::doc"]
	f.SHA256 = strings.Repeat("0", 64)
	if err = agent.db.RecordDriveFile(ctx, f, "", clock); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(25 * time.Hour)
	if err = agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	run := lastRun(t, agent, OffsiteRunKind)
	rep := offsiteReport(t, agent)
	if *run.OK || rep.Outcome != OffsiteOutcomeDamaged || rep.Sample.Mismatched != 1 ||
		!slices.Contains(n.titles(), "homecloud: off-site copy damaged") {
		t.Fatalf("mismatch: ok=%v %+v, alerts %q", *run.OK, rep, n.titles())
	}
	events, err := agent.db.Events(ctx, ledger.EventQuery{Kinds: []string{ledger.EventOffsiteMismatch}, Text: "notes"}, 0, 10)
	if err != nil || len(events) != 1 || events[0].Library != ledger.DriveLibrary || events[0].Asset != "FILE::doc" {
		t.Fatalf("mismatch events: %+v, %v", events, err)
	}
	// A run that found damage is complete: not retried before its interval.
	if last, err := agent.db.LastCompletedRun(ctx, OffsiteRunKind); err != nil || last.ID != run.ID {
		t.Fatalf("a run that found damage is not complete: %v", err)
	}
}

func TestOffsiteReportsRepositoryDamage(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	agent.cfg.Offsite.ReadParts = 1
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	packs, err := filepath.Glob(filepath.Join(strings.TrimPrefix(repo.Repository, "rclone:local:"), "data", "*", "*"))
	if err != nil || len(packs) == 0 {
		t.Fatalf("packs: %v %v", packs, err)
	}
	for _, p := range packs {
		data, readErr := os.ReadFile(p) //nolint:gosec // a pack of the test's own repository
		if readErr != nil {
			t.Fatal(readErr)
		}
		data[len(data)/2] ^= 0xff
		if writeErr := os.WriteFile(p, data, 0o600); writeErr != nil { //nolint:gosec // a pack of the test's own repository
			t.Fatal(writeErr)
		}
	}
	clock = clock.Add(25 * time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	rep := offsiteReport(t, agent)
	if rep.Outcome != OffsiteOutcomeDamaged || rep.CheckErrors == 0 || len(rep.BrokenPacks) == 0 ||
		!slices.Contains(n.titles(), "homecloud: off-site copy damaged") {
		t.Fatalf("damaged repository: %+v, alerts %q", rep, n.titles())
	}
	// A run that found damage does not make the copy current.
	if since, err := OffsiteFreshSince(ctx, agent.db, OffsiteRunKind); err != nil || !since.Equal(clock.Add(-25*time.Hour)) {
		t.Fatalf("fresh since %v, %v; want the run before the damage", since, err)
	}
}

// damageFileContents ruins every pack that holds file contents, and reports
// whether the second part of 256 would read one of them. Packs with folders
// stay whole, since every check reads those.
func damageFileContents(t *testing.T, repo restic.Repo) (inSecondPart bool) {
	t.Helper()
	dir := filepath.FromSlash(strings.TrimPrefix(repo.Repository, "rclone:local:"))
	run := func(args ...string) []byte {
		cmd := platform.Command(context.Background(), repo.Binary,
			append([]string{"--repo", dir, "--password-file", repo.PasswordFile, "--cache-dir", repo.CacheDir}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("restic %q: %v", args, err)
		}
		return out
	}
	damaged := 0
	for _, id := range strings.Fields(string(run("list", "index"))) {
		var index struct {
			Packs []struct {
				ID    string `json:"id"`
				Blobs []struct {
					Type string `json:"type"`
				} `json:"blobs"`
			} `json:"packs"`
		}
		if err := json.Unmarshal(run("cat", "index", id), &index); err != nil {
			t.Fatal(err)
		}
		for _, p := range index.Packs {
			if p.Blobs[0].Type != "data" { // restic never mixes the two
				continue
			}
			file := filepath.Join(dir, "data", p.ID[:2], p.ID)
			info, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			// The same size, so only reading it shows the damage.
			if err := os.WriteFile(file, make([]byte, info.Size()), 0o600); err != nil {
				t.Fatal(err)
			}
			damaged++
			inSecondPart = inSecondPart || p.ID[:2] == "01"
		}
	}
	if damaged == 0 {
		t.Fatal("the repository has no pack with file contents")
	}
	return inSecondPart
}

// A sample that cannot be restored proves nothing: the run failed, alerts and
// is tried again at the next cycle, and the copy keeps the date it had.
func TestOffsiteSampleNotRestoredFailsTheRun(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	// The check then reads only packs whose id starts with byte n-1.
	agent.cfg.Offsite.ReadParts = 256
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	good := clock
	if rep := offsiteReport(t, agent); rep.Outcome != OffsiteOutcomeOK {
		t.Fatalf("first copy: %+v", rep)
	}
	if damageFileContents(t, repo) {
		t.Skip("the next check would read a damaged pack")
	}
	clock = clock.Add(25 * time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	run, rep := lastRun(t, agent, OffsiteRunKind), offsiteReport(t, agent)
	if *run.OK || rep.Outcome != OffsiteOutcomeError || rep.Sample.Errored == 0 || rep.Sample.Mismatched != 0 || rep.Error == "" ||
		!slices.Contains(n.titles(), "homecloud: off-site copy failed") {
		t.Fatalf("ok=%v %+v, alerts %q", *run.OK, rep, n.titles())
	}
	if last, err := agent.db.LastCompletedRun(ctx, OffsiteRunKind); err != nil || last.ID == run.ID {
		t.Fatalf("the failed run counts as completed: %+v, %v", last, err)
	}
	if since, err := OffsiteFreshSince(ctx, agent.db, OffsiteRunKind); err != nil || !since.Equal(good) {
		t.Fatalf("fresh since %v, %v; want %v", since, err, good)
	}
}

func TestOffsiteIncompleteUploadContinues(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	agent.cfg.Offsite.MaxDuration = config.Duration(time.Nanosecond)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	rep := offsiteReport(t, agent)
	if rep.Outcome != OffsiteOutcomeIncomplete || rep.Error == "" || slices.Contains(n.titles(), "homecloud: off-site copy failed") {
		t.Fatalf("cut short: %+v, alerts %q", rep, n.titles())
	}
	// Incomplete is not complete: the next cycle continues, and its lock
	// (if the cut left one) does not stop the check.
	agent.cfg.Offsite.MaxDuration = config.Duration(time.Hour)
	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if rep = offsiteReport(t, agent); rep.Outcome != OffsiteOutcomeOK {
		t.Fatalf("continued: %+v", rep)
	}
}

func TestOffsiteAlertsWhenStale(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, _ := offsiteAgent(t, &clock) // the repository is never created
	ctx := context.Background()
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	stale := "homecloud: off-site copy is out of date"
	if slices.Contains(n.titles(), stale) {
		t.Fatal("stale on the first run")
	}
	clock = clock.Add(73 * time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(n.titles(), stale) {
		t.Fatalf("no stale alert after 73h without a copy: %q", n.titles())
	}
	since, err := OffsiteFreshSince(ctx, agent.db, OffsiteRunKind)
	if err != nil || !since.Equal(time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("fresh since %v, %v; want the first run's start", since, err)
	}
}

// The first run after the agent was off for longer than stale_after makes the
// copy current again, so it raises no alert.
func TestOffsiteNotStaleOnceCopied(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := agent.maintain(ctx); err != nil {
			t.Fatal(err)
		}
		if rep := offsiteReport(t, agent); rep.Outcome != OffsiteOutcomeOK {
			t.Fatalf("run at %s: %+v", clock, rep)
		}
		clock = clock.Add(73 * time.Hour)
	}
	if slices.Contains(n.titles(), "homecloud: off-site copy is out of date") {
		t.Fatalf("a copy just made is called out of date: %q", n.titles())
	}
}

func offsiteReport(t *testing.T, a *Agent) OffsiteReport {
	t.Helper()
	rep, err := ParseOffsiteReport(lastRun(t, a, OffsiteRunKind).Detail)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// An alert lost to the network is sent by the next cycle, not after
// notify.repeat_every.
func TestAlertNotSentIsTriedAgain(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n, _ := offsiteAgent(t, &clock)
	ctx := context.Background()
	m := notify.Msg{Title: "lasting"}
	n.err = errors.New("no network")
	agent.alerts.Lasting(ctx, "k", m)
	n.err = nil
	for range 2 { // sent once, then throttled
		clock = clock.Add(time.Hour)
		agent.alerts.Lasting(ctx, "k", m)
	}
	if got := n.titles(); !slices.Equal(got, []string{"lasting"}) {
		t.Fatalf("alerts %q, want one", got)
	}
}

// fakeRestic stands in for restic 0.20.0 where a test needs one that hangs:
// everything works, but check answers nothing for a minute.
func fakeRestic(args []string) int {
	switch {
	case args[0] == "version":
		fmt.Println("restic 0.20.0 compiled with go1.27.4 on test/amd64")
	case slices.Contains(args, "backup"):
		fmt.Println(`{"message_type":"summary","files_new":1,"snapshot_id":"abc"}`)
	case slices.Contains(args, "check"):
		time.Sleep(time.Minute)
	}
	return 0
}

// fakeOffsiteAgent is a test agent whose off-site copy uses fakeRestic.
func fakeOffsiteAgent(t *testing.T, clock *time.Time) (*Agent, *recordingNotifier) {
	t.Helper()
	agent, n, _ := verifiedAgent(t, clock)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	repo := restic.Repo{Binary: exe, Repository: filepath.Join(dir, "repo"), PasswordFile: filepath.Join(dir, "password"), CacheDir: dir}
	agent.cfg.Offsite = config.Offsite{
		Repository: repo.Repository, ResticBinary: exe, ResticVersion: "0.20.0",
		Interval: config.Duration(24 * time.Hour), MaxDuration: config.Duration(10 * time.Second),
		ReadParts: 1, SampleFiles: 1, StaleAfter: config.Duration(72 * time.Hour),
	}
	agent.offsiteRepo = func() (restic.Repo, error) { return repo, nil }
	return agent, n
}

// A check that hangs is stopped at offsite.max_duration: the run failed,
// alerts and says which settings to change, and the agent goes on.
func TestOffsiteHangingCheckIsStopped(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n := fakeOffsiteAgent(t, &clock)
	began := time.Now()
	if err := agent.maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 50*time.Second {
		t.Fatalf("maintenance took %s: the check was not stopped", took)
	}
	run, rep := lastRun(t, agent, OffsiteRunKind), offsiteReport(t, agent)
	if *run.OK || rep.Outcome != OffsiteOutcomeError || rep.SnapshotID != "abc" ||
		!strings.HasPrefix(rep.Error, "checking the copy took longer than offsite.max_duration (10s): raise it, or raise offsite.read_parts") ||
		!slices.Contains(n.titles(), "homecloud: off-site copy failed") {
		t.Fatalf("ok=%v %+v, alerts %q", *run.OK, rep, n.titles())
	}
}

// The job itself refuses a restic that is not the pinned one.
func TestOffsiteRefusesAnotherVersion(t *testing.T) {
	clock := time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)
	agent, n := fakeOffsiteAgent(t, &clock)
	agent.cfg.Offsite.ResticVersion = "0.21.0"
	if err := agent.maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	rep := offsiteReport(t, agent)
	if rep.Outcome != OffsiteOutcomeError || rep.Error != "restic: version 0.20.0 found, 0.21.0 required" || rep.SnapshotID != "" ||
		!slices.Contains(n.titles(), "homecloud: off-site copy failed") {
		t.Fatalf("%+v, alerts %q", rep, n.titles())
	}
}
