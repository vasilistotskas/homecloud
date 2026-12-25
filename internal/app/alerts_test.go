package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/platform"
)

// count is how many alerts with title got out.
func (r *recordingNotifier) count(title string) int {
	n := 0
	for _, t := range r.titles() {
		if t == title {
			n++
		}
	}
	return n
}

// A drive problem is told of until it ends: a lost message is sent by the
// next cycle, then once a period, and at once when the state changes.
func TestDriveProblemAlertsUntilItEnds(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, n, _ := verifiedAgent(t, &clock)
	const attention, unread = "homecloud: archive storage needs attention", "homecloud: drive health can't be read"
	warn := func(what string) func(context.Context, platform.Drive) (platform.DriveHealth, error) {
		return func(context.Context, platform.Drive) (platform.DriveHealth, error) {
			return platform.DriveHealth{Protocol: "NVMe", Warnings: []string{what}}, nil
		}
	}
	mediaErrors := func(context.Context, platform.Drive) (platform.DriveHealth, error) {
		return platform.DriveHealth{Protocol: "NVMe", MediaErrors: new(uint64(1))}, nil
	}
	healthy := agent.readDrive
	unreadable := func(context.Context, platform.Drive) (platform.DriveHealth, error) {
		return platform.DriveHealth{}, errors.New("no answer")
	}
	for _, step := range []struct {
		name              string
		read              func(context.Context, platform.Drive) (platform.DriveHealth, error)
		offline           bool
		after             time.Duration
		attention, unread int
	}{
		{"found while offline", warn("spare"), true, time.Hour, 0, 0},
		{"online again", warn("spare"), false, time.Hour, 1, 0},
		{"the same an hour later", warn("spare"), false, time.Hour, 1, 0},
		{"the same a day later", warn("spare"), false, 24 * time.Hour, 2, 0},
		{"less bad", mediaErrors, false, time.Hour, 3, 0},
		{"healthy", healthy, false, time.Hour, 3, 0},
		{"the first problem again", warn("spare"), false, time.Hour, 4, 0},
		{"no answer any more", unreadable, false, time.Hour, 4, 1},
	} {
		clock = clock.Add(step.after)
		agent.readDrive = step.read
		n.err = nil
		if step.offline {
			n.err = errors.New("no network")
		}
		if err := agent.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if a, u := n.count(attention), n.count(unread); a != step.attention || u != step.unread {
			t.Fatalf("%s: %d %q and %d %q alerts, want %d and %d", step.name, a, attention, u, unread, step.attention, step.unread)
		}
	}
}

// Damage found while offline is told of once the network is back.
func TestDamageAlertWaitsForTheNetwork(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, n, photo := verifiedAgent(t, &clock)
	ctx := context.Background()
	if err := os.WriteFile(photo, []byte("bit rot"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.err = errors.New("no network")
	if err := agent.maintain(ctx); err != nil {
		t.Fatal(err)
	}
	n.err = nil
	agent.alerts.Deliver(ctx)
	agent.alerts.Deliver(ctx)
	if got := n.count("homecloud: archived files changed on disk"); got != 1 {
		t.Fatalf("%d alerts, want 1: %q", got, n.titles())
	}
}

// Failures that last alert once a period, whichever step fails.
func TestLastingFailuresAlertOncePerPeriod(t *testing.T) {
	for _, tc := range []struct {
		title string
		fail  func(t *testing.T, a *Agent)
	}{
		{"homecloud: download failed", func(t *testing.T, _ *Agent) { t.Setenv("HOMECLOUD_FAKE_KEI_SYNC_EXIT", "1") }},
		{"homecloud: Apple account needs attention", func(t *testing.T, _ *Agent) { t.Setenv("HOMECLOUD_FAKE_KEI_SYNC_EXIT", "4") }},
		{"homecloud: photos are not being checked", func(t *testing.T, _ *Agent) {
			t.Setenv("HOMECLOUD_FAKE_KEI_MANIFEST", filepath.Join(t.TempDir(), "missing.json"))
		}},
	} {
		t.Run(tc.title, func(t *testing.T) {
			clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
			agent, n, _ := verifiedAgent(t, &clock)
			tc.fail(t, agent)
			for i, want := range []int{1, 1, 2} {
				clock = clock.Add([]time.Duration{time.Hour, time.Hour, 23 * time.Hour}[i])
				_ = agent.Cycle(context.Background()) // it fails; the alert is what counts here
				if got := n.count(tc.title); got != want {
					t.Fatalf("cycle %d: %d alerts, want %d: %q", i+1, got, want, n.titles())
				}
			}
		})
	}
}

// One failed iCloud Drive sync is a hiccup, two in a row are a problem.
func TestDriveSyncAlertsWhenItKeepsFailing(t *testing.T) {
	clock := time.Date(2026, 10, 6, 3, 0, 0, 0, time.UTC)
	agent, n, _ := verifiedAgent(t, &clock)
	agent.icloudSession = func() (string, error) { return "", errors.New("no answer") }
	// The sync before was fine.
	id, err := agent.db.StartRun(context.Background(), DriveSyncRunKind, clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.db.FinishRun(context.Background(), id, true, DriveSyncReport{Outcome: DriveOutcomeOK}, clock); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(24 * time.Hour)
	for i, want := range []int{0, 1, 1} {
		if err := agent.maintain(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := n.count("homecloud: iCloud Drive is not fully archived"); got != want {
			t.Fatalf("sync %d: %d alerts, want %d", i+1, got, want)
		}
		clock = clock.Add(time.Hour)
	}
	if !slices.Contains(n.titles(), "homecloud: no iPhone backup yet") {
		t.Fatal("the other jobs did not run")
	}
}
