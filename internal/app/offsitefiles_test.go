package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/restic"
)

func TestFilesFoldersAreCopiedOnlyWithOffsite(t *testing.T) {
	offsite := config.Offsite{Repository: "/srv/restic", Interval: config.Duration(24 * time.Hour)}
	folders := config.Files{Locations: []config.Location{{Name: "Uploads", Path: "/srv/uploads"}}}
	for _, tt := range []struct {
		name string
		cfg  config.Config
		want time.Duration
	}{
		{"neither", config.Config{}, 0},
		{"no off-site copy", config.Config{Files: folders}, 0},
		{"no folder", config.Config{Offsite: offsite}, 0},
		{"both", config.Config{Offsite: offsite, Files: folders}, 24 * time.Hour},
	} {
		if got := MaintenanceEvery(&tt.cfg)[OffsiteFilesRunKind]; got != tt.want {
			t.Errorf("%s: every %s, want %s", tt.name, got, tt.want)
		}
	}
}

// addFolder adds a Files location holding files (slash paths), and returns its path.
func addFolder(t *testing.T, a *Agent, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFolder(t, dir, files)
	a.cfg.Files.Locations = append(a.cfg.Files.Locations, config.Location{Name: name, Path: dir})
	return dir
}

func writeFolder(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func filesReport(t *testing.T, a *Agent) OffsiteFilesReport {
	t.Helper()
	rep, err := ParseOffsiteFilesReport(lastRun(t, a, OffsiteFilesRunKind).Detail)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

const filesAlert = "homecloud: a Files folder is not in the off-site copy"

// Every folder gets a snapshot that restores what is in it, without unfinished
// uploads and the trash, and the next one takes only what is new.
func TestOffsiteCopiesFilesFolders(t *testing.T) {
	clock := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	uploads := addFolder(t, agent, "Uploads", map[string]string{
		"Ταξίδι 1/IMG [1].heic":           "a photo",
		".homecloud/trash/ab/content":     "deleted",
		".homecloud/uploads/unfinished":   "half",
		"Ταξίδι 1/.homecloud-not-ours.md": "the owner's",
	})
	addFolder(t, agent, "Empty", nil)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	rep := filesReport(t, agent)
	if !*lastRun(t, agent, OffsiteFilesRunKind).OK || rep.Outcome != OffsiteOutcomeOK || rep.Error != "" || len(rep.Folders) != 2 {
		t.Fatalf("first copy: %+v", rep)
	}
	if f := rep.Folders[0]; f.Name != "Uploads" || f.SnapshotID == "" || f.TotalFiles != 2 || f.FilesNew != 2 {
		t.Fatalf("Uploads: %+v", f)
	}
	if f := rep.Folders[1]; f.Name != "Empty" || f.SnapshotID == "" || f.TotalFiles != 0 {
		t.Fatalf("Empty: %+v", f)
	}
	dump := func(snapshot, name string) (string, error) {
		p, err := platform.SnapshotPath(filepath.Join(uploads, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = repo.Dump(ctx, snapshot, p, &out)
		return out.String(), err
	}
	first := rep.Folders[0].SnapshotID
	if got, err := dump(first, "Ταξίδι 1/IMG [1].heic"); err != nil || got != "a photo" {
		t.Fatalf("restored %q, %v", got, err)
	}
	for _, name := range []string{".homecloud/trash/ab/content", ".homecloud/uploads/unfinished"} {
		if _, err := dump(first, name); !errors.Is(err, restic.ErrNotFound) {
			t.Errorf("%s is in the copy: %v", name, err)
		}
	}
	at, err := OffsiteFoldersAt(ctx, agent.db)
	if err != nil || len(at) != 2 || !at[uploads].Equal(clock) {
		t.Fatalf("copied at %v, %v; want %s at %s", at, err, uploads, clock)
	}

	// The archive's own copy is as it was: neither run disturbs the other.
	if arch := offsiteReport(t, agent); arch.Outcome != OffsiteOutcomeOK {
		t.Fatalf("the archive's copy: %+v", arch)
	}

	writeFolder(t, uploads, map[string]string{"new.pdf": "a document"})
	clock = clock.Add(25 * time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	rep = filesReport(t, agent)
	if f := rep.Folders[0]; rep.Outcome != OffsiteOutcomeOK || f.FilesNew != 1 || f.FilesChanged != 0 || f.TotalFiles != 3 {
		t.Fatalf("second copy: %+v", rep)
	}
	if slices.Contains(n.titles(), filesAlert) {
		t.Fatalf("alerts %q", n.titles())
	}
}

// An upload stopped at the time limit goes on at the next cycle, without an alert.
func TestOffsiteFilesUploadContinues(t *testing.T) {
	clock := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	agent, n, repo := offsiteAgent(t, &clock)
	ctx := context.Background()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	addFolder(t, agent, "Uploads", map[string]string{"a.mov": "a video"})
	agent.cfg.Offsite.MaxDuration = config.Duration(time.Nanosecond)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if rep := filesReport(t, agent); rep.Outcome != OffsiteOutcomeIncomplete || rep.Error == "" || slices.Contains(n.titles(), filesAlert) {
		t.Fatalf("cut short: %+v, alerts %q", rep, n.titles())
	}
	agent.cfg.Offsite.MaxDuration = config.Duration(time.Hour)
	clock = clock.Add(time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if rep := filesReport(t, agent); rep.Outcome != OffsiteOutcomeOK {
		t.Fatalf("continued: %+v", rep)
	}
}

// A folder that cannot be opened fails the run, alerts and is tried again at
// the next cycle; the other folders are copied all the same.
func TestOffsiteFilesFolderMissing(t *testing.T) {
	clock := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	agent, n := fakeOffsiteAgent(t, &clock)
	agent.cfg.Offsite.MaxDuration = config.Duration(time.Hour)
	ctx := context.Background()
	copyFolders := func() {
		t.Helper()
		if ran, err := agent.runIfDue(ctx, OffsiteFilesRunKind, 24*time.Hour, PhaseCopyingOffsite, agent.copyOffsiteFiles); err != nil || !ran {
			t.Fatalf("ran=%v, %v", ran, err)
		}
	}
	gone := addFolder(t, agent, "Videos", nil)
	uploads := addFolder(t, agent, "Uploads", nil)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	copyFolders()
	rep := filesReport(t, agent)
	if *lastRun(t, agent, OffsiteFilesRunKind).OK || rep.Outcome != OffsiteOutcomeError || rep.Error != "1 of 2 folders not copied in full" ||
		len(rep.Folders) != 2 || rep.Folders[0].Error == "" || rep.Folders[0].SnapshotID != "" ||
		rep.Folders[1].Error != "" || rep.Folders[1].SnapshotID != "abc" || !slices.Contains(n.titles(), filesAlert) {
		t.Fatalf("%+v, alerts %q", rep, n.titles())
	}
	if at, err := OffsiteFoldersAt(ctx, agent.db); err != nil || len(at) != 0 {
		t.Fatalf("copied at %v, %v; want none", at, err)
	}
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	copyFolders()
	if rep = filesReport(t, agent); rep.Outcome != OffsiteOutcomeOK {
		t.Fatalf("once the folder is back: %+v", rep)
	}
	// A folder configured after the run is not said to be in the copy.
	added := addFolder(t, agent, "New", nil)
	at, err := OffsiteFoldersAt(ctx, agent.db)
	if _, known := at[added]; err != nil || known || !at[uploads].Equal(clock) {
		t.Fatalf("copied at %v, %v; want %s without %s", at, err, uploads, added)
	}
}

// Both runs meet a repository that cannot be used: the owner is told once.
func TestOffsiteFilesShareTheRepositoryAlert(t *testing.T) {
	clock := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	agent, n := fakeOffsiteAgent(t, &clock)
	addFolder(t, agent, "Uploads", nil)
	agent.cfg.Offsite.ResticVersion = "0.21.0"
	ctx := context.Background()
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if rep := filesReport(t, agent); rep.Outcome != OffsiteOutcomeError || rep.Error != "restic: version 0.20.0 found, 0.21.0 required" || rep.Folders != nil {
		t.Fatalf("%+v", rep)
	}
	count := func(title string) (c int) {
		for _, got := range n.titles() {
			if got == title {
				c++
			}
		}
		return c
	}
	if c := count("homecloud: off-site copy failed"); c != 1 {
		t.Fatalf("%d alerts, want 1: %q", c, n.titles())
	}
	clock = clock.Add(73 * time.Hour)
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if c := count("homecloud: off-site copy of the Files folders is out of date"); c != 1 {
		t.Fatalf("%d stale alerts, want 1: %q", c, n.titles())
	}
}
