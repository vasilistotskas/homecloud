package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

// Platform-specific absolute paths and volume ids come from config_<os>_test.go.
var (
	testKeiBinary  = filepath.Join(testTools, "kei", "kei")
	testKeiConfig  = filepath.Join(testRoot, "kei", "config.toml")
	testFFprobeBin = filepath.Join(testTools, "ffmpeg", "ffprobe")
	testFFmpegBin  = filepath.Join(testTools, "ffmpeg", "ffmpeg")
	testBackupDir  = filepath.Join(testTools, "ledger-backups")
	testIPhoneDir  = filepath.Join(testTools, "MobileSync", "Backup")
	testArchiveID  = "0a1b2c3d-1111-4222-8333-444455556666"
)

// validTOML is a complete valid configuration.
var validTOML = strings.NewReplacer(
	"@ROOT@", testRoot, "@ARCHIVE_ID@", testArchiveID,
	"@KEI_BINARY@", testKeiBinary, "@KEI_CONFIG@", testKeiConfig, "@FFPROBE@", testFFprobeBin, "@FFMPEG@", testFFmpegBin, "@BACKUP_DIR@", testBackupDir, "@IPHONE_DIR@", testIPhoneDir,
	"@DRIVE_HEALTH@", testDriveHealthTOML,
).Replace(`
[storage]
root = '@ROOT@'
archive_id = '@ARCHIVE_ID@'
min_free_percent = 15

[icloud]
apple_id = "someone@example.com"
include_hidden = true
request_timeout = "1m"
quiet_after = "336h"

[kei]
binary = '@KEI_BINARY@'
version = "0.26.0"
checkpoint_alert_cycles = 3
max_duration = "12h"
config = '@KEI_CONFIG@'

[ffmpeg]
ffprobe = '@FFPROBE@'
ffmpeg = '@FFMPEG@'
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
server = "https://ntfy.sh"
topic = "hc_0123456789abcdefABCDEF"
repeat_every = "24h"
timeout = "30s"

[schedule]
sync_interval = "1h"
scrub_interval = "168h"
scrub_fraction = 0.05

[backup]
dir = '@BACKUP_DIR@'
interval = "24h"
keep = 14

[iphone_backup]
dirs = ['@IPHONE_DIR@']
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
@DRIVE_HEALTH@`)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadValid(t *testing.T) {
	cfg, err := Load(writeConfig(t, validTOML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := &Config{
		Storage: Storage{
			Root:           testRoot,
			ArchiveID:      testArchiveID,
			MinFreePercent: 15,
		},
		ICloud: ICloud{AppleID: "someone@example.com", IncludeHidden: new(true), RequestTimeout: Duration(time.Minute), QuietAfter: Duration(336 * time.Hour)},
		Kei:    Kei{Binary: testKeiBinary, Version: "0.26.0", Config: testKeiConfig, CheckpointAlertCycles: 3, MaxDuration: Duration(12 * time.Hour)},
		FFmpeg: FFmpeg{
			FFprobe: testFFprobeBin, FFmpeg: testFFmpegBin, Version: "9.1",
			ProbeTimeout: Duration(5 * time.Minute), Renderers: 4, RenderTimeout: Duration(2 * time.Minute),
		},
		Verify: Verify{Workers: 4},
		Web:    Web{Listen: "127.0.0.1:8790", PublicOrigin: new(""), SessionTTL: Duration(168 * time.Hour)},
		Notify: Notify{
			Server: "https://ntfy.sh", Topic: "hc_0123456789abcdefABCDEF",
			RepeatEvery: Duration(24 * time.Hour), Timeout: Duration(30 * time.Second),
		},
		Schedule: Schedule{SyncInterval: Duration(time.Hour), ScrubInterval: Duration(168 * time.Hour), ScrubFraction: 0.05},
		Backup:   Backup{Dir: testBackupDir, Interval: Duration(24 * time.Hour), Keep: 14},
		Drive:    Drive{SyncInterval: Duration(6 * time.Hour), Workers: 4, StallTimeout: Duration(2 * time.Minute)},
		IPhoneBackup: IPhoneBackup{
			Dirs: []string{testIPhoneDir}, Keep: 3, MaxAge: Duration(168 * time.Hour),
			CheckInterval: Duration(24 * time.Hour), MaxShrinkPercent: 50,
			ReadInterval: Duration(168 * time.Hour), StalledAfter: Duration(6 * time.Hour),
		},
		Logs:         Logs{MaxSizeMB: 20, MaxBackups: 10},
		DriveHealth:  testDriveHealth,
		Smartctl:     testSmartctl,
		SafeToDelete: SafeToDelete{MinAge: Duration(8760 * time.Hour), HealthMaxAge: Duration(24 * time.Hour)},
	}
	if diff := cmp.Diff(want, cfg); diff != "" {
		t.Errorf("config mismatch (-want +got):\n%s", diff)
	}
}

const viewerTOML = `
[viewer]
url = "http://immich-server:2283"
photos_path = "/mnt/archive/Photos"
timeout = "30s"
`

func TestLoadViewer(t *testing.T) {
	cfg, err := Load(writeConfig(t, validTOML+viewerTOML))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Viewer{URL: "http://immich-server:2283", PhotosPath: "/mnt/archive/Photos", Timeout: Duration(30 * time.Second)}
	if diff := cmp.Diff(want, cfg.Viewer); diff != "" {
		t.Errorf("viewer mismatch (-want +got):\n%s", diff)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	_, err := Load(writeConfig(t, validTOML+"\n[storage.extra]\ntypo = 1\n"))
	if err == nil || !strings.Contains(err.Error(), "unknown keys") {
		t.Fatalf("want unknown-keys error, got %v", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.toml")); err == nil {
		t.Fatal("want error for missing file")
	}
}

func TestValidate(t *testing.T) {
	base := func() Config {
		cfg, err := Load(writeConfig(t, validTOML))
		if err != nil {
			t.Fatal(err)
		}
		return *cfg
	}
	viewer := func(mutate func(*Viewer)) func(*Config) {
		return func(c *Config) {
			c.Viewer = Viewer{URL: "http://immich-server:2283", PhotosPath: "/mnt/archive/Photos", Timeout: Duration(30 * time.Second)}
			mutate(&c.Viewer)
		}
	}
	offsite := func(mutate func(*Offsite)) func(*Config) {
		return func(c *Config) {
			c.Offsite = testOffsite()
			mutate(&c.Offsite)
		}
	}
	files := func(mutate func(*Files)) func(*Config) {
		return func(c *Config) {
			c.Files = testFiles()
			mutate(&c.Files)
		}
	}
	tests := []struct {
		name    string
		mutate  func(*Config)
		wantErr string
	}{
		{"files location without a name", files(func(f *Files) { f.Locations[0].Name = "" }), "files.locations name"},
		{"files location name with spaces around", files(func(f *Files) { f.Locations[0].Name = " Uploads" }), "files.locations name"},
		{"files location name with a slash", files(func(f *Files) { f.Locations[0].Name = "Up/loads" }), "must not contain a slash"},
		{"files location name too long", files(func(f *Files) { f.Locations[0].Name = strings.Repeat("a", MaxLocationName+1) }), "files.locations name"},
		{"files location names twice", files(func(f *Files) { f.Locations[1].Name = "UPLOADS" }), "twice"},
		{"files location relative", files(func(f *Files) { f.Locations[0].Path = "Uploads" }), "clean absolute path"},
		{"files location not clean", files(func(f *Files) { f.Locations[0].Path += string(filepath.Separator) }), "clean absolute path"},
		{"files location is the archive", files(func(f *Files) { f.Locations[0].Path = testRoot }), "apart from storage.root"},
		{"files location inside the archive", files(func(f *Files) {
			f.Locations[0].Path = filepath.Join(testRoot, "Photos")
		}), "apart from storage.root"},
		{"files location holds the archive", files(func(f *Files) { f.Locations[0].Path = filepath.Dir(testRoot) }), "apart from storage.root"},
		{"files location holds the ledger backups", files(func(f *Files) { f.Locations[0].Path = testTools }), "apart from backup.dir"},
		{"files location inside another", files(func(f *Files) {
			f.Locations[1].Path = filepath.Join(f.Locations[0].Path, "Phone")
		}), "must be apart"},
		{"files trash kept too briefly", files(func(f *Files) { f.TrashRetention = Duration(time.Hour) }), "files.trash_retention"},
		{"files uploads kept too long", files(func(f *Files) { f.UploadExpiry = Duration(60 * 24 * time.Hour) }), "files.upload_expiry"},
		{"files settings without locations", files(func(f *Files) { f.Locations = nil }), "need at least one"},
		{"iphone photos without a quiet limit", func(c *Config) { c.IPhonePhotos.Inbox = filepath.Join(filepath.Dir(testRoot), "phone") }, "iphone_photos.quiet_after"},
		{"iphone photos inbox relative", func(c *Config) { c.IPhonePhotos.Inbox = "inbox" }, "iphone_photos.inbox"},
		{"iphone photos inbox inside the archive", func(c *Config) { c.IPhonePhotos.Inbox = filepath.Join(testRoot, "inbox") }, "apart from storage.root"},
		{"iphone photos inbox holds the ledger backups", func(c *Config) { c.IPhonePhotos.Inbox = testTools }, "apart from backup.dir"},
		{"iphone photos inbox in a files location", func(c *Config) {
			c.Files = testFiles()
			c.IPhonePhotos.Inbox = filepath.Join(c.Files.Locations[0].Path, "inbox")
		}, "apart from files.locations"},
		{"viewer without url", viewer(func(v *Viewer) { v.URL = "" }), "viewer.url"},
		{"viewer url with a path", viewer(func(v *Viewer) { v.URL = "http://immich-server:2283/api" }), "viewer.url"},
		{"viewer url with credentials", viewer(func(v *Viewer) { v.URL = "http://me:pw@immich-server:2283" }), "viewer.url"},
		{"viewer url over ftp", viewer(func(v *Viewer) { v.URL = "ftp://immich-server" }), "viewer.url"},
		{"viewer photos path relative", viewer(func(v *Viewer) { v.PhotosPath = "mnt/archive/Photos" }), "viewer.photos_path"},
		{"viewer photos path not clean", viewer(func(v *Viewer) { v.PhotosPath = "/mnt/archive/Photos/" }), "viewer.photos_path"},
		{"viewer photos path a Windows path", viewer(func(v *Viewer) { v.PhotosPath = `E:\HomeCloud\Photos` }), "viewer.photos_path"},
		{"viewer photos path the root", viewer(func(v *Viewer) { v.PhotosPath = "/" }), "viewer.photos_path"},
		{"viewer timeout too short", viewer(func(v *Viewer) { v.Timeout = Duration(time.Second) }), "viewer.timeout"},
		{"relative root", func(c *Config) { c.Storage.Root = `HomeCloud` }, "storage.root"},
		{"bad archive id", func(c *Config) { c.Storage.ArchiveID = "not-an-archive" }, "storage.archive_id"},
		{"free percent zero", func(c *Config) { c.Storage.MinFreePercent = 0 }, "storage.min_free_percent"},
		{"free percent 100", func(c *Config) { c.Storage.MinFreePercent = 100 }, "storage.min_free_percent"},
		{"no apple id", func(c *Config) { c.ICloud.AppleID = "" }, "icloud.apple_id"},
		{"display-name apple id", func(c *Config) { c.ICloud.AppleID = "Me <me@example.com>" }, "icloud.apple_id"},
		{"hidden unset", func(c *Config) { c.ICloud.IncludeHidden = nil }, "icloud.include_hidden"},
		{"relative kei binary", func(c *Config) { c.Kei.Binary = `kei.exe` }, "kei.binary"},
		{"loose kei version", func(c *Config) { c.Kei.Version = "0.24" }, "kei.version"},
		{"alert on a single kept checkpoint", func(c *Config) { c.Kei.CheckpointAlertCycles = 1 }, "kei.checkpoint_alert_cycles"},
		{"kept checkpoint alert too late", func(c *Config) { c.Kei.CheckpointAlertCycles = 101 }, "kei.checkpoint_alert_cycles"},
		{"safe to delete within a day", func(c *Config) { c.SafeToDelete.MinAge = Duration(23 * time.Hour) }, "safe_to_delete.min_age"},
		{"a sync limit too short", func(c *Config) { c.Kei.MaxDuration = Duration(59 * time.Minute) }, "kei.max_duration"},
		{"a sync limit over a week", func(c *Config) { c.Kei.MaxDuration = Duration(169 * time.Hour) }, "kei.max_duration"},
		{"drive health older than a week", func(c *Config) { c.SafeToDelete.HealthMaxAge = Duration(169 * time.Hour) }, "safe_to_delete.health_max_age"},
		{"drive health expired before the next cycle", func(c *Config) { c.SafeToDelete.HealthMaxAge = c.Schedule.SyncInterval }, "safe_to_delete.health_max_age"},
		{"safe to delete after a lifetime", func(c *Config) { c.SafeToDelete.MinAge = Duration(87601 * time.Hour) }, "safe_to_delete.min_age"},
		{"loose ffmpeg version", func(c *Config) { c.FFmpeg.Version = "latest" }, "ffmpeg.version"},
		{"ffmpeg major version only", func(c *Config) { c.FFmpeg.Version = "9" }, "ffmpeg.version"},
		{"ffmpeg build name", func(c *Config) { c.FFmpeg.Version = "9.1-full_build" }, "ffmpeg.version"},
		{"relative ffmpeg", func(c *Config) { c.FFmpeg.FFmpeg = "ffmpeg.exe" }, "ffmpeg.ffmpeg"},
		{"non-loopback listen", func(c *Config) { c.Web.Listen = "0.0.0.0:8790" }, "web.listen"},
		{"ipv6 loopback listen", func(c *Config) { c.Web.Listen = "[::1]:8790" }, "127.0.0.1"},
		{"listen without port", func(c *Config) { c.Web.Listen = "127.0.0.1" }, "web.listen"},
		{"http ntfy", func(c *Config) { c.Notify.Server = "http://ntfy.sh" }, "notify.server"},
		{"ntfy with path", func(c *Config) { c.Notify.Server = "https://ntfy.sh/topic" }, "notify.server"},
		{"short topic", func(c *Config) { c.Notify.Topic = "short" }, "notify.topic"},
		{"sync too frequent", func(c *Config) { c.Schedule.SyncInterval = Duration(time.Second) }, "schedule.sync_interval"},
		{"scrub too frequent", func(c *Config) { c.Schedule.ScrubInterval = Duration(time.Minute) }, "schedule.scrub_interval"},
		{"scrub fraction zero", func(c *Config) { c.Schedule.ScrubFraction = 0 }, "schedule.scrub_fraction"},
		{"scrub fraction above one", func(c *Config) { c.Schedule.ScrubFraction = 1.5 }, "schedule.scrub_fraction"},
		{"relative backup dir", func(c *Config) { c.Backup.Dir = "backups" }, "backup.dir"},
		{"backup too frequent", func(c *Config) { c.Backup.Interval = Duration(time.Minute) }, "backup.interval"},
		{"keep no backups", func(c *Config) { c.Backup.Keep = 0 }, "backup.keep"},
		{"drive syncs too often", func(c *Config) { c.Drive.SyncInterval = Duration(time.Minute) }, "drive.sync_interval"},
		{"no drive workers", func(c *Config) { c.Drive.Workers = 0 }, "drive.workers"},
		{"drive stall timeout too short", func(c *Config) { c.Drive.StallTimeout = Duration(time.Second) }, "drive.stall_timeout"},
		{"iphone dir twice", func(c *Config) {
			c.IPhoneBackup.Dirs = append(c.IPhoneBackup.Dirs, strings.ToUpper(c.IPhoneBackup.Dirs[0]))
		}, "iphone_backup.dirs"},
		{"iphone check slower than max age", func(c *Config) { c.IPhoneBackup.CheckInterval = Duration(200 * time.Hour) }, "iphone_backup.check_interval"},
		{"iphone read more often than checks", func(c *Config) { c.IPhoneBackup.ReadInterval = Duration(time.Hour) }, "iphone_backup.read_interval"},
		{"iphone stalled too soon", func(c *Config) { c.IPhoneBackup.StalledAfter = Duration(time.Minute) }, "iphone_backup.stalled_after"},
		{"alerts repeat too often", func(c *Config) { c.Notify.RepeatEvery = Duration(time.Minute) }, "notify.repeat_every"},
		{"no iphone backup dirs", func(c *Config) { c.IPhoneBackup.Dirs = nil }, "iphone_backup.dirs"},
		{"icloud requests time out too soon", func(c *Config) { c.ICloud.RequestTimeout = Duration(time.Second) }, "icloud.request_timeout"},
		{"icloud quiet too soon", func(c *Config) { c.ICloud.QuietAfter = Duration(time.Hour) }, "icloud.quiet_after"},
		{"icloud quiet after more than a year", func(c *Config) { c.ICloud.QuietAfter = Duration(8761 * time.Hour) }, "icloud.quiet_after"},
		{"probe timeout too long", func(c *Config) { c.FFmpeg.ProbeTimeout = Duration(2 * time.Hour) }, "ffmpeg.probe_timeout"},
		{"no renderers", func(c *Config) { c.FFmpeg.Renderers = 0 }, "ffmpeg.renderers"},
		{"render timeout too short", func(c *Config) { c.FFmpeg.RenderTimeout = Duration(time.Second) }, "ffmpeg.render_timeout"},
		{"no verify workers", func(c *Config) { c.Verify.Workers = 0 }, "verify.workers"},
		{"public origin not set", func(c *Config) { c.Web.PublicOrigin = nil }, "web.public_origin"},
		{"public origin over http", func(c *Config) { c.Web.PublicOrigin = new("http://nas.example.ts.net") }, "web.public_origin"},
		{"public origin with a path", func(c *Config) { c.Web.PublicOrigin = new("https://nas.example.ts.net/app") }, "web.public_origin"},
		{"public origin in upper case", func(c *Config) { c.Web.PublicOrigin = new("https://NAS.example.ts.net") }, "web.public_origin"},
		{"browser sessions too long", func(c *Config) { c.Web.SessionTTL = Duration(1000 * time.Hour) }, "web.session_ttl"},
		{"notify timeout too short", func(c *Config) { c.Notify.Timeout = Duration(time.Second) }, "notify.timeout"},
		{"log files too large", func(c *Config) { c.Logs.MaxSizeMB = 4096 }, "logs.max_size_mb"},
		{"no rotated logs kept", func(c *Config) { c.Logs.MaxBackups = 0 }, "logs.max_backups"},
		{"relative iphone backup dir", func(c *Config) { c.IPhoneBackup.Dirs = []string{"Backup"} }, "iphone_backup.dirs"},
		{"iphone max age too short", func(c *Config) { c.IPhoneBackup.MaxAge = Duration(time.Minute) }, "iphone_backup.max_age"},
		{"iphone checks too frequent", func(c *Config) { c.IPhoneBackup.CheckInterval = Duration(time.Minute) }, "iphone_backup.check_interval"},
		{"iphone shrink 100", func(c *Config) { c.IPhoneBackup.MaxShrinkPercent = 100 }, "iphone_backup.max_shrink_percent"},
		{"iphone keep negative", func(c *Config) { c.IPhoneBackup.Keep = -1 }, "iphone_backup.keep"},
		{"iphone keep too many", func(c *Config) { c.IPhoneBackup.Keep = 101 }, "iphone_backup.keep"},
		{"relative incoming", func(c *Config) { c.IPhoneBackup.Incoming = "incoming" }, "iphone_backup.incoming"},
		{"incoming without copies", func(c *Config) {
			c.IPhoneBackup.Incoming, c.IPhoneBackup.Keep = filepath.Join(testTools, "incoming"), 0
		}, "iphone_backup.keep must be at least 1"},
		{"incoming is the archive", func(c *Config) { c.IPhoneBackup.Incoming = testRoot }, "apart from storage.root"},
		{"incoming inside the archive", func(c *Config) {
			c.IPhoneBackup.Incoming = filepath.Join(testRoot, "iPhone backups")
		}, "apart from storage.root"},
		{"incoming holds the ledger backups", func(c *Config) { c.IPhoneBackup.Incoming = filepath.Dir(testBackupDir) }, "apart from backup.dir"},
		{"incoming is Apple's backup folder", func(c *Config) { c.IPhoneBackup.Incoming = testIPhoneDir }, "apart from iphone_backup.dirs entry"},
		{"offsite without repository", offsite(func(o *Offsite) { o.Repository = "" }), "offsite.repository"},
		{"offsite repository with spaces around", offsite(func(o *Offsite) { o.Repository = " rclone:drive:x" }), "offsite.repository"},
		{"offsite restic relative", offsite(func(o *Offsite) { o.ResticBinary = "restic" }), "offsite.restic_binary"},
		{"offsite restic version loose", offsite(func(o *Offsite) { o.ResticVersion = "0.20" }), "offsite.restic_version"},
		{"offsite rclone missing", offsite(func(o *Offsite) { o.RcloneBinary = "" }), "offsite.rclone_binary"},
		{"offsite rclone version missing", offsite(func(o *Offsite) { o.RcloneVersion = "" }), "offsite.rclone_version"},
		{"offsite rclone for a local repository", offsite(func(o *Offsite) { o.Repository = testTools }), "for a repository starting with"},
		{"offsite interval short", offsite(func(o *Offsite) { o.Interval = Duration(time.Minute) }), "offsite.interval"},
		{"offsite max duration short", offsite(func(o *Offsite) { o.MaxDuration = Duration(time.Minute) }), "offsite.max_duration"},
		{"more offsite read parts than restic takes", offsite(func(o *Offsite) { o.ReadParts = 257 }), "offsite.read_parts"},
		{"offsite read parts zero", offsite(func(o *Offsite) { o.ReadParts = 0 }), "offsite.read_parts"},
		{"offsite sample files zero", offsite(func(o *Offsite) { o.SampleFiles = 0 }), "offsite.sample_files"},
		{"offsite stale before two intervals", offsite(func(o *Offsite) { o.StaleAfter = o.Interval }), "offsite.stale_after"},
		{"offsite over a Files folder whose path is a pattern", func(c *Config) {
			c.Offsite, c.Files = testOffsite(), testFiles()
			c.Files.Locations[0].Path += "[1]"
		}, "restic reads its excludes as patterns"},
		{"drive health expired before the Files folders are copied", func(c *Config) {
			c.Offsite, c.Files = testOffsite(), testFiles()
			c.SafeToDelete.HealthMaxAge = c.Schedule.SyncInterval + 3*c.Offsite.MaxDuration
		}, "safe_to_delete.health_max_age"},
		{"offsite over an archive whose path is a pattern", func(c *Config) {
			c.Offsite = testOffsite()
			c.Storage.Root = filepath.Join(filepath.Dir(testRoot), "Home[Cloud]")
		}, "storage.root"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base()
			tt.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

// testOffsite is a valid [offsite] section: a repository behind rclone.
func testOffsite() Offsite {
	return Offsite{
		Repository:   "rclone:homecloud-offsite:homecloud-offsite",
		ResticBinary: filepath.Join(testTools, "restic", "restic"), ResticVersion: "0.20.0",
		RcloneBinary: filepath.Join(testTools, "rclone", "rclone"), RcloneVersion: "1.76.1",
		Interval: Duration(24 * time.Hour), MaxDuration: Duration(4 * time.Hour),
		ReadParts: 30, SampleFiles: 20, StaleAfter: Duration(72 * time.Hour),
	}
}

func TestValidOffsite(t *testing.T) {
	cfg, err := Load(writeConfig(t, validTOML))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Offsite.Enabled() {
		t.Fatal("[offsite] enabled without the section")
	}
	cfg.Offsite = testOffsite()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid [offsite] refused: %v", err)
	}
	// A repository restic reaches without rclone needs no rclone.
	cfg.Offsite.Repository = filepath.Join(filepath.Dir(testTools), "restic-repo")
	cfg.Offsite.RcloneBinary, cfg.Offsite.RcloneVersion = "", ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid local [offsite] refused: %v", err)
	}
}

// [iphone_backup] is optional as a whole; one that is there names a folder.
func TestIPhoneBackupIsOptional(t *testing.T) {
	section := regexp.MustCompile(`(?s)\[iphone_backup\]\n.*?\n\n`)
	if !section.MatchString(validTOML) {
		t.Fatal("no [iphone_backup] section to leave out")
	}
	cfg, err := Load(writeConfig(t, section.ReplaceAllString(validTOML, "")))
	if err != nil {
		t.Fatalf("refused without [iphone_backup]: %v", err)
	}
	if cfg.IPhoneBackup.Enabled() {
		t.Fatal("[iphone_backup] enabled without the section")
	}
	_, err = Load(writeConfig(t, section.ReplaceAllString(validTOML, "[iphone_backup]\ndirs = []\n\n")))
	if err == nil || !strings.Contains(err.Error(), "iphone_backup.dirs or iphone_backup.incoming must name where backups are") {
		t.Fatalf("a section naming no folder: %v", err)
	}
}

// testFiles is a valid [files] section: two locations beside the archive.
func testFiles() Files {
	parent := filepath.Dir(testRoot)
	return Files{
		Locations: []Location{
			{Name: "Uploads", Path: filepath.Join(parent, "Uploads")},
			{Name: "Old PC", Path: filepath.Join(parent, "Old-PC")},
		},
		TrashRetention: Duration(30 * 24 * time.Hour),
		UploadExpiry:   Duration(7 * 24 * time.Hour),
	}
}

func TestValidFiles(t *testing.T) {
	cfg, err := Load(writeConfig(t, validTOML))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Files = testFiles()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid [files] refused: %v", err)
	}
}

// FFmpeg numbers a release MAJOR.MINOR and its point releases MAJOR.MINOR.PATCH.
func TestValidFFmpegVersions(t *testing.T) {
	for _, v := range []string{"9.1", "9.0.2", "10.0", "9.10.1"} {
		cfg, err := Load(writeConfig(t, validTOML))
		if err != nil {
			t.Fatal(err)
		}
		cfg.FFmpeg.Version = v
		if err := cfg.Validate(); err != nil {
			t.Errorf("ffmpeg.version %q refused: %v", v, err)
		}
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	var cfg Config
	err := cfg.Validate()
	if err == nil {
		t.Fatal("want errors for zero config")
	}
	for _, key := range []string{"storage.root", "kei.binary", "web.listen", "notify.topic", "schedule.scrub_fraction", "backup.dir"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("joined error missing %q", key)
		}
	}
}

func TestDurationRejectsGarbage(t *testing.T) {
	var d Duration
	if err := d.UnmarshalText([]byte("soon")); err == nil {
		t.Fatal("want parse error")
	}
}

func TestResolvePrecedence(t *testing.T) {
	t.Setenv(EnvPath, "")
	def, err := DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Resolve(""); err != nil || got != def {
		t.Fatalf("Resolve(\"\") = %q, %v; want the default %q", got, err, def)
	}
	t.Setenv(EnvPath, "from-env.toml")
	if got, _ := Resolve(""); got != "from-env.toml" {
		t.Fatalf("Resolve with %s = %q", EnvPath, got)
	}
	if got, _ := Resolve("from-flag.toml"); got != "from-flag.toml" {
		t.Fatalf("Resolve with a flag = %q; the flag must win", got)
	}
}
