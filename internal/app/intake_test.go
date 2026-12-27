package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/kei"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/policy"
)

const phoneQuietAfter = 5 * 24 * time.Hour

var phoneTaken = time.Date(2026, 9, 30, 23, 30, 0, 0, time.UTC)

// phoneAgent is an agent whose archive holds the fixture's photo from iCloud
// and that takes in what is in the returned inbox.
func phoneAgent(t *testing.T) (agent *Agent, notes *recordingNotifier, clock *time.Time, inboxDir string) {
	t.Helper()
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	agent, notes = newTestAgent(t, fixture(t, false), "0", &now)
	inboxDir = t.TempDir()
	agent.cfg.IPhonePhotos = config.IPhonePhotos{Inbox: inboxDir, QuietAfter: config.Duration(phoneQuietAfter)}
	return agent, notes, &now, inboxDir
}

// deliver writes a file as the phone's app does: dated when it was taken.
func deliver(t *testing.T, inboxDir, name, content string) {
	t.Helper()
	file := filepath.Join(inboxDir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil { //nolint:gosec // a name under t.TempDir()
		t.Fatal(err)
	}
	if err := os.Chtimes(file, phoneTaken, phoneTaken); err != nil {
		t.Fatal(err)
	}
}

func cycleReport(t *testing.T, a *Agent) CycleReport {
	t.Helper()
	ctx := context.Background()
	if err := a.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	run, err := a.db.LastCompletedRun(ctx, CycleRunKind)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ParseCycleReport(run.Detail)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// phoneFiles are the archive's files from the phone: content by path, with
// the id in each name left out.
func phoneFiles(t *testing.T, a *Agent) map[string]string {
	t.Helper()
	out := map[string]string{}
	dir := filepath.Join(a.cfg.Storage.Root, PhonePhotosDir)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // the test's own archive
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.ModTime().Equal(phoneTaken) {
			t.Errorf("%s is dated %s, want when it was taken", p, info.ModTime())
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		ext := filepath.Ext(rel)
		name, id, _ := strings.Cut(strings.TrimSuffix(rel, ext), "-")
		if len(id) != 12 {
			t.Errorf("%s has no id in its name", rel)
		}
		out[filepath.ToSlash(name)+ext] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func libraryNames(t *testing.T, a *Agent) []string {
	t.Helper()
	page, err := a.db.LibraryPage(context.Background(), ledger.LibraryQuery{LibraryFilter: ledger.LibraryFilter{HiddenDir: kei.HiddenPrefix}, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range page {
		out = append(out, p.Library+" "+string(p.Kind)+" "+p.Filename)
	}
	slices.Sort(out)
	return out
}

func TestTakeInArchivesWhatThePhoneSent(t *testing.T) {
	agent, notes, _, in := phoneAgent(t)
	deliver(t, in, "2026-10-01/IMG_1.HEIC", "one")
	deliver(t, in, "2026-10-01/IMG_2.HEIC", "two")
	deliver(t, in, "2026-10-01/IMG_2.AAE", "how it was edited")
	deliver(t, in, "2026-10-01/IMG_E2.heic", "two, edited")

	rep := cycleReport(t, agent)
	if p := rep.Phone; p.Listed != 2 || p.TakenIn != 2 || p.Files != 3 || p.Bytes != int64(len("one"+"two"+"two, edited")) || p.Failed != 0 {
		t.Errorf("report = %+v", p)
	}
	// By the month it was taken in UTC, whatever folder the app chose.
	want := map[string]string{"2026/09/IMG_1.HEIC": "one", "2026/09/IMG_2.HEIC": "two", "2026/09/IMG_E2.heic": "two, edited"}
	if got := phoneFiles(t, agent); !mapsEqual(got, want) {
		t.Errorf("archived %q, want %q", got, want)
	}
	counts, err := agent.db.StateCounts(t.Context())
	if err != nil || counts[ledger.StateVerified] != 3 {
		t.Errorf("states = %v, %v; want both and iCloud's photo verified", counts, err)
	}
	if got := libraryNames(t, agent); !slices.Equal(got, []string{
		"PrimarySync photo IMG_0001_QUFBQTA.HEIC", "iPhone photo IMG_1.HEIC", "iPhone photo IMG_2.HEIC",
	}) {
		t.Errorf("library = %q", got)
	}
	if got := notes.titles(); len(got) != 0 {
		t.Errorf("alerts = %q", got)
	}

	// Nothing comes twice, and what leaves the phone stays in the archive.
	if err := os.RemoveAll(filepath.Join(in, "2026-10-01")); err != nil {
		t.Fatal(err)
	}
	deliver(t, in, "2026-10-02/IMG_1.HEIC", "one")
	if p := cycleReport(t, agent).Phone; p.Listed != 1 || p.TakenIn != 0 {
		t.Errorf("second report = %+v", p)
	}
	if got := phoneFiles(t, agent); !mapsEqual(got, want) {
		t.Errorf("after the second cycle %q, want %q", got, want)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// A Live Photo's video that arrives after its picture joins it.
func TestTakeInJoinsALateVideo(t *testing.T) {
	agent, _, _, in := phoneAgent(t)
	deliver(t, in, "d/IMG_1.HEIC", "picture")
	cycleReport(t, agent)
	deliver(t, in, "d/Live/IMG_1.MOV", "video")
	if p := cycleReport(t, agent).Phone; p.TakenIn != 1 || p.Files != 1 {
		t.Errorf("report = %+v, want the video alone", p)
	}
	if got := libraryNames(t, agent); !slices.Contains(got, "iPhone live IMG_1.HEIC") || len(got) != 2 {
		t.Errorf("library = %q", got)
	}
}

// The fixture's photo came through iCloud: the phone's copy of it is left
// out, with the reduced video "Optimise iPhone Storage" leaves on the phone.
func TestTakeInLeavesOutWhatICloudHas(t *testing.T) {
	agent, _, _, in := phoneAgent(t)
	have, err := os.ReadFile(fixturePhoto(agent.cfg.Storage.Root))
	if err != nil {
		t.Fatal(err)
	}
	deliver(t, in, "d/IMG_0001.HEIC", string(have))
	deliver(t, in, "d/Live/IMG_0001.MOV", "reduced")
	if p := cycleReport(t, agent).Phone; p.Listed != 1 || p.TakenIn != 0 {
		t.Errorf("report = %+v", p)
	}
	// Edited since: the edit exists only on the phone, so the photo comes.
	deliver(t, in, "d/IMG_E0001.HEIC", "a new edit")
	if p := cycleReport(t, agent).Phone; p.TakenIn != 1 || p.Files != 3 {
		t.Errorf("report with the edit = %+v", p)
	}
}

// Google Photos holds only the edited version of an edited photo: when the
// phone sent both, Google's copy adds nothing.
func TestTakeInLeavesOutPartOfAPhotoItHas(t *testing.T) {
	agent, _, _, in := phoneAgent(t)
	deliver(t, in, "2026-10-01/IMG_2.HEIC", "two")
	deliver(t, in, "2026-10-01/IMG_E2.heic", "two, edited")
	deliver(t, in, "takeout/IMG_2.HEIC", "two, edited")
	if p := cycleReport(t, agent).Phone; p.Listed != 2 || p.TakenIn != 1 || p.Files != 2 {
		t.Errorf("report = %+v, want the pair alone", p)
	}
	deliver(t, in, "takeout/IMG_2(1).HEIC", "two, edited")
	if p := cycleReport(t, agent).Phone; p.Listed != 3 || p.TakenIn != 0 {
		t.Errorf("second report = %+v", p)
	}
}

// Google Photos' edited version came first: once the phone sends the photo
// with its edit, that pair is shown and Google's copy is not.
func TestEditThatCameBeforeItsPhotoIsShownOnce(t *testing.T) {
	agent, _, _, in := phoneAgent(t)
	deliver(t, in, "takeout/IMG_2.HEIC", "two, edited")
	deliver(t, in, "takeout/IMG_3.HEIC", "three")
	cycleReport(t, agent)
	icloud := "PrimarySync photo IMG_0001_QUFBQTA.HEIC"
	if got := libraryNames(t, agent); !slices.Equal(got, []string{icloud, "iPhone photo IMG_2.HEIC", "iPhone photo IMG_3.HEIC"}) {
		t.Fatalf("library = %q", got)
	}
	deliver(t, in, "2026-10-01/IMG_2.HEIC", "two")
	deliver(t, in, "2026-10-01/IMG_E2.heic", "two, edited")
	if p := cycleReport(t, agent).Phone; p.TakenIn != 1 || p.Files != 2 {
		t.Errorf("report = %+v, want the pair", p)
	}
	if got := libraryNames(t, agent); !slices.Equal(got, []string{icloud, "iPhone photo IMG_2.HEIC", "iPhone photo IMG_3.HEIC"}) {
		t.Errorf("library = %q", got)
	}
}

// A photo the phone sent first and iCloud brought later is shown once, and
// only iCloud's is judged for the safe-to-delete report.
func TestPhotoFromBothIsShownOnce(t *testing.T) {
	agent, _, clock, in := phoneAgent(t)
	photo := fixturePhoto(agent.cfg.Storage.Root)
	have, err := os.ReadFile(photo) //nolint:gosec // the test's own fixture
	if err != nil {
		t.Fatal(err)
	}
	manifest := os.Getenv("HOMECLOUD_FAKE_KEI_MANIFEST")
	rows, err := os.ReadFile(manifest) //nolint:gosec // the test's own fixture
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(manifest, []byte("[]"), 0o600); err != nil { //nolint:gosec // the test's own fixture
		t.Fatal(err)
	}
	deliver(t, in, "d/IMG_0001.HEIC", string(have))
	cycleReport(t, agent)
	if got := libraryNames(t, agent); !slices.Equal(got, []string{"iPhone photo IMG_0001.HEIC"}) {
		t.Fatalf("library = %q", got)
	}
	if err = os.WriteFile(manifest, rows, 0o600); err != nil { //nolint:gosec // the test's own fixture
		t.Fatal(err)
	}
	cycleReport(t, agent)
	if got := libraryNames(t, agent); !slices.Equal(got, []string{"PrimarySync photo IMG_0001_QUFBQTA.HEIC"}) {
		t.Errorf("library = %q, want iCloud's alone", got)
	}
	st, _ := agent.hub.Snapshot()
	r, err := BuildSafeToDelete(t.Context(), agent.db, agent.cfg, st.Storage, *clock)
	if err != nil || len(r.Counts) != 1 || r.Counts[policy.AwaitingScrub] != 1 {
		t.Errorf("safe to delete judged %v, %v; want iCloud's photo alone", r.Counts, err)
	}
}

// What cannot be archived alerts, and does not hold up the rest.
func TestAlertsWhenThePhoneStopsSending(t *testing.T) {
	agent, notes, clock, in := phoneAgent(t)
	const title = "homecloud: no new photos from your iPhone"
	alerts := func() (n int) {
		t.Helper()
		cycleReport(t, agent)
		for _, got := range notes.titles() {
			if got == title {
				n++
			}
		}
		return n
	}
	start := *clock
	*clock = start.Add(100 * 24 * time.Hour)
	if n := alerts(); n != 0 {
		t.Fatalf("%d alerts before anything arrived", n)
	}
	deliver(t, in, "d/IMG_1.HEIC", "one")
	arrived := *clock
	if n := alerts(); n != 0 {
		t.Fatalf("%d alerts as a photo arrives", n)
	}
	*clock = arrived.Add(phoneQuietAfter)
	if n := alerts(); n != 0 {
		t.Fatalf("%d alerts at the limit", n)
	}
	*clock = arrived.Add(phoneQuietAfter + time.Hour)
	if n := alerts(); n != 1 {
		t.Fatalf("%d alerts past the limit, want 1", n)
	}
	deliver(t, in, "d/IMG_2.HEIC", "two")
	*clock = clock.Add(30 * 24 * time.Hour)
	if n := alerts(); n != 1 {
		t.Fatalf("%d alerts after a new photo, want no other", n)
	}
}

func TestTakeInAlertsOnAnUnknownFile(t *testing.T) {
	agent, notes, _, in := phoneAgent(t)
	deliver(t, in, "d/IMG_1.HEIC", "one")
	deliver(t, in, "d/IMG_2.xyz", "?")
	if p := cycleReport(t, agent).Phone; p.TakenIn != 1 || p.Unknown != 1 {
		t.Errorf("report = %+v", p)
	}
	if got := notes.titles(); !slices.Equal(got, []string{"homecloud: photos from your iPhone are not archived"}) {
		t.Errorf("alerts = %q", got)
	}
}

func TestTakeInAlertsWithoutTheInbox(t *testing.T) {
	agent, notes, _, in := phoneAgent(t)
	if err := os.RemoveAll(in); err != nil {
		t.Fatal(err)
	}
	if err := agent.Cycle(t.Context()); err == nil || !strings.Contains(err.Error(), "iphone_photos.inbox") {
		t.Errorf("cycle = %v, want the missing folder named", err)
	}
	if got := notes.titles(); !slices.Equal(got, []string{"homecloud: photos from your iPhone are not archived"}) {
		t.Errorf("alerts = %q", got)
	}
}

// A copy an interrupted cycle placed but did not record is adopted; another
// file in its place is never replaced.
func TestTakeInFindsAFileInPlace(t *testing.T) {
	for _, tt := range []struct {
		content string
		failed  int
	}{{"one", 0}, {"not it", 1}} {
		agent, _, _, in := phoneAgent(t)
		deliver(t, in, "d/IMG_1.HEIC", "one")
		cycleReport(t, agent)
		var placed string
		if err := agent.db.EachHeldFile(t.Context(), func(h ledger.HeldFile) error {
			if h.Library == ledger.PhoneLibrary {
				placed = h.LocalPath.In(agent.cfg.Storage.Root)
			}
			return nil
		}); err != nil || placed == "" {
			t.Fatalf("placed %q, %v", placed, err)
		}

		// Another agent on the same archive, whose ledger knows nothing of it.
		fresh, _, _, _ := phoneAgent(t)
		fresh.cfg.IPhonePhotos.Inbox = in
		there := filepath.Join(fresh.cfg.Storage.Root, strings.TrimPrefix(placed, agent.cfg.Storage.Root))
		if err := os.MkdirAll(filepath.Dir(there), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(there, []byte(tt.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := cycleReport(t, fresh).Phone; p.Failed != tt.failed || p.TakenIn != 1-tt.failed {
			t.Errorf("over %q: report = %+v", tt.content, p)
		}
		if got, err := os.ReadFile(there); err != nil || string(got) != tt.content { //nolint:gosec // the test's own archive
			t.Errorf("the file in place is %q, %v; want %q", got, err, tt.content)
		}
	}
}

// A damaged file from the phone is repaired from the inbox, and stays in
// quarantine when the inbox no longer has it.
func TestRepairOfAPhonePhoto(t *testing.T) {
	for _, tt := range []struct {
		name     string
		inInbox  bool
		state    ledger.AssetState
		archived string
	}{
		{"still in the inbox", true, ledger.StateVerified, "one"},
		{"gone from the inbox", false, ledger.StateQuarantined, "bad"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent, _, clock, in := phoneAgent(t)
			ctx := t.Context()
			deliver(t, in, "d/IMG_1.HEIC", "one")
			cycleReport(t, agent)
			var held ledger.HeldFile
			if err := agent.db.EachHeldFile(ctx, func(h ledger.HeldFile) error {
				if h.Library == ledger.PhoneLibrary {
					held = h
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			file := held.LocalPath.In(agent.cfg.Storage.Root)
			if err := os.WriteFile(file, []byte("bad"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, ok := agent.scrub(ctx); ok {
				t.Fatal("the scrub passed a damaged file")
			}
			if !tt.inInbox {
				if err := os.Remove(filepath.Join(in, "d", "IMG_1.HEIC")); err != nil {
					t.Fatal(err)
				}
				cycleReport(t, agent)
			}
			*clock = clock.Add(time.Hour)
			if err := agent.db.RequestRepair(ctx, held.Library, held.AssetID, *clock); err != nil {
				t.Fatal(err)
			}
			cycleReport(t, agent)
			d, err := agent.db.Asset(ctx, held.Library, held.AssetID)
			if err != nil || d.State != tt.state {
				t.Errorf("state = %v, %v; want %s", d.State, err, tt.state)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != tt.archived { //nolint:gosec // the test's own archive
				t.Errorf("archived %q, %v; want %q", got, err, tt.archived)
			}
			if repairs, err := agent.db.Repairs(ctx); err != nil || len(repairs) != 0 {
				t.Errorf("repairs left: %+v, %v", repairs, err)
			}
		})
	}
}
