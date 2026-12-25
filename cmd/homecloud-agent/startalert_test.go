package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/notify"
)

// fakeNotifier keeps what was sent, or fails with err.
type fakeNotifier struct {
	sent []notify.Msg
	err  error
}

func (f *fakeNotifier) Send(_ context.Context, m notify.Msg) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, m)
	return nil
}

func testStartAlert(t *testing.T, clock *time.Time) (startAlert, *fakeNotifier) {
	t.Helper()
	n := &fakeNotifier{}
	return startAlert{
		// The state folder does not exist yet on a first start.
		path:  filepath.Join(t.TempDir(), "state", startAlertFile),
		every: 24 * time.Hour, notifier: n, now: func() time.Time { return *clock },
	}, n
}

func TestStartAlertOncePerPeriod(t *testing.T) {
	clock := time.Date(2026, 12, 14, 1, 31, 0, 0, time.UTC)
	s, n := testStartAlert(t, &clock)
	for _, step := range []struct {
		name  string
		after time.Duration
		start bool // a good start comes first
		want  bool
	}{
		{"first refused start", 0, false, true},
		{"tried again", 5 * time.Minute, false, false},
		{"just under the period", 23*time.Hour + 54*time.Minute, false, false},
		{"a period later", time.Minute, false, true},
		{"after a good start", 5 * time.Minute, true, true},
		{"the clock went back", -48 * time.Hour, false, true},
	} {
		clock = clock.Add(step.after)
		if step.start {
			if err := s.started(); err != nil {
				t.Fatal(err)
			}
		}
		if sent, err := s.refused(context.Background(), nil); err != nil || sent != step.want {
			t.Fatalf("%s: sent %v, %v; want %v", step.name, sent, err, step.want)
		}
	}
	if len(n.sent) != 4 {
		t.Fatalf("%d alerts, want 4", len(n.sent))
	}
	if err := errors.Join(s.started(), s.started()); err != nil {
		t.Fatalf("a good start without an alert before it: %v", err)
	}
}

// An alert that did not get out (no network right after a boot) is tried
// again at the next start.
func TestStartAlertNotSentIsTriedAgain(t *testing.T) {
	clock := time.Date(2026, 12, 14, 1, 31, 0, 0, time.UTC)
	s, n := testStartAlert(t, &clock)
	n.err = errors.New("no network")
	if sent, err := s.refused(context.Background(), nil); sent || !errors.Is(err, n.err) {
		t.Fatalf("sent %v, %v; want the send's error", sent, err)
	}
	n.err = nil
	if sent, err := s.refused(context.Background(), nil); !sent || err != nil {
		t.Fatalf("next start: sent %v, %v", sent, err)
	}
}

func TestStartAlertUnreadableTimeSends(t *testing.T) {
	clock := time.Date(2026, 12, 14, 1, 31, 0, 0, time.UTC)
	s, _ := testStartAlert(t, &clock)
	if err := s.record(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, []byte("not a time"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sent, err := s.refused(context.Background(), nil); !sent || err == nil {
		t.Fatalf("sent %v, %v; want it sent and the bad file reported", sent, err)
	}
	if sent, err := s.refused(context.Background(), nil); sent || err != nil {
		t.Fatalf("after the file was replaced: sent %v, %v", sent, err)
	}
}

func TestStartAlertSaysWhichChecks(t *testing.T) {
	clock := time.Date(2026, 12, 14, 1, 31, 0, 0, time.UTC)
	s, n := testStartAlert(t, &clock)
	if _, err := s.refused(context.Background(), []string{"restic version", "drive health"}); err != nil {
		t.Fatal(err)
	}
	want := "homecloud could not start, so nothing is synced, checked or backed up. " +
		"These checks failed: restic version, drive health. The agent's log has the details."
	if m := n.sent[0]; m.Title != "homecloud: not running" || m.Body != want || m.Priority != notify.PriorityHigh {
		t.Fatalf("alert = %+v", m)
	}
}

// TestRefusedStartAlertsOnce runs the agent on an archive folder that was
// never set up: both starts are refused before anything is written there, and
// one alert is sent, which names the check but no folder.
func TestRefusedStartAlertsOnce(t *testing.T) {
	dir := t.TempDir()
	// Registered after TempDir, so it runs first: Windows deletes no open file.
	t.Cleanup(func() {
		if err := debug.SetCrashOutput(nil, debug.CrashOptions{}); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{"LocalAppData", "XDG_STATE_HOME"} {
		t.Setenv(name, filepath.Join(dir, "state"))
	}
	var bodies []string // written by the server while a start waits for its answer
	ntfy := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var m struct {
			Title   string `json:"title"`
			Message string `json:"message"`
		}
		if err := json.UnmarshalRead(r.Body, &m); err != nil {
			t.Error(err)
		}
		bodies = append(bodies, m.Title+"\n"+m.Message)
	}))
	defer ntfy.Close()
	// The notifier uses the default transport, which must trust the test server.
	transport := http.DefaultTransport
	http.DefaultTransport = ntfy.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport })

	root := filepath.Join(dir, "archive")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	toml := refusedConfig
	if runtime.GOOS == "linux" {
		toml += refusedSmartctl
	}
	cfg := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfg, []byte(strings.NewReplacer("@DIR@", dir, "@SEP@", string(filepath.Separator), "@NTFY@", ntfy.URL).Replace(toml)), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := runAgent([]string{"--config", cfg})
		if !errors.Is(err, errLogged) || !strings.Contains(err.Error(), "environment checks (homecloud doctor)") {
			t.Fatalf("runAgent = %v; want the environment checks to refuse", err)
		}
	}
	want := "homecloud: not running\nhomecloud could not start, so nothing is synced, checked or backed up. " +
		"These checks failed: archive. The agent's log has the details."
	if !slices.Equal(bodies, []string{want}) {
		t.Fatalf("alerts = %q, want %q once", bodies, want)
	}
	// Another drive may be mounted there: nothing was written to it.
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("the unconfirmed archive folder holds %v, %v", entries, err)
	}
}

// refusedConfig is a valid configuration whose archive has no marker and
// whose programs and Files folder do not exist.
const refusedConfig = `
[storage]
root = '@DIR@@SEP@archive'
archive_id = "0a1b2c3d-1111-4222-8333-444455556666"
min_free_percent = 1
[icloud]
apple_id = "someone@example.com"
include_hidden = true
request_timeout = "1m"
quiet_after = "336h"
[kei]
binary = '@DIR@@SEP@tools@SEP@kei'
version = "0.26.0"
checkpoint_alert_cycles = 3
max_duration = "12h"
config = '@DIR@@SEP@archive@SEP@kei@SEP@config.toml'
[ffmpeg]
ffprobe = '@DIR@@SEP@tools@SEP@ffprobe'
ffmpeg = '@DIR@@SEP@tools@SEP@ffmpeg'
version = "9.1"
probe_timeout = "5m"
renderers = 4
render_timeout = "2m"
[verify]
workers = 4
[web]
listen = "127.0.0.1:8790"
public_origin = ""
session_ttl = "168h"
[notify]
server = "@NTFY@"
topic = "hc_0123456789abcdefABCDEF"
repeat_every = "24h"
timeout = "30s"
[schedule]
sync_interval = "1h"
scrub_interval = "168h"
scrub_fraction = 0.05
[backup]
dir = '@DIR@@SEP@backups'
interval = "24h"
keep = 14
[iphone_backup]
dirs = ['@DIR@@SEP@iphone']
keep = 3
max_age = "168h"
check_interval = "24h"
max_shrink_percent = 50
read_interval = "168h"
stalled_after = "6h"
[drive]
sync_interval = "6h"
workers = 4
stall_timeout = "2m"
[safe_to_delete]
min_age = "8760h"
health_max_age = "24h"
[logs]
max_size_mb = 20
max_backups = 10
[files]
trash_retention = "720h"
upload_expiry = "168h"
[[files.locations]]
name = "Holiday"
path = '@DIR@@SEP@uploads'
`

// refusedSmartctl is where Linux reads drive health.
const refusedSmartctl = `
[drive_health]
source = "smartctl"
[smartctl]
binary = '@DIR@@SEP@tools@SEP@smartctl'
version = "7.5"
timeout = "1m"
`
