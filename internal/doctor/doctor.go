// Package doctor runs read-only environment checks for homecloud.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/archive"
	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/health"
	"github.com/vasilistotskas/homecloud/internal/iphonecopy"
	"github.com/vasilistotskas/homecloud/internal/kei"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/restic"
	"github.com/vasilistotskas/homecloud/internal/smartctl"
	"github.com/vasilistotskas/homecloud/internal/thumbs"
	"github.com/vasilistotskas/homecloud/internal/verify"
	"github.com/vasilistotskas/homecloud/internal/viewer"
)

// Result is the outcome of one check.
type Result struct {
	// Name says what was checked. It goes into push alerts, so it names no
	// folder, account or anything else of the owner's.
	Name   string
	Detail string
	Err    error
}

// OK reports whether the check passed.
func (r Result) OK() bool { return r.Err == nil }

// Run executes every check; it never stops early so all problems are visible.
func Run(ctx context.Context, cfg *config.Config) []Result {
	return slices.Concat(Archive(cfg.Storage), Startup(ctx, cfg), Running(ctx, cfg))
}

// Archive confirms that storage.root is the configured archive. Until it is,
// nothing may be written there: another drive may be mounted in its place.
func Archive(s config.Storage) []Result {
	return []Result{checkDir("archive root", s.Root), checkArchive(s)}
}

// Startup checks what the agent cannot run without, beyond Archive: who can
// reach the archive and its records, and the programs every cycle uses.
func Startup(ctx context.Context, cfg *config.Config) []Result {
	return []Result{
		checkPrivate("archive access", cfg.Storage.Root),
		checkBackupVolume(cfg),
		checkPrivate("ledger backup access", cfg.Backup.Dir),
		checkKeiConfig(cfg),
		checkPrivate("kei folder access", filepath.Dir(cfg.Kei.Config)),
		checkPin(ctx, "kei version", kei.Pin(cfg.Kei).Check),
		checkPin(ctx, "ffprobe version", verify.FFprobePin(cfg.FFmpeg).Check),
		checkPin(ctx, "ffmpeg version", thumbs.FFmpegPin(cfg.FFmpeg).Check),
	}
}

// Running checks what the running agent meets and reports itself, each at the
// job it belongs to. None of it stops a start: a full or failing drive is when
// the off-site copy and the ledger backup matter most, and a part that is
// down (the viewer, a Files folder, the off-site programs) takes only itself.
func Running(ctx context.Context, cfg *config.Config) []Result {
	results := []Result{checkSpace(cfg.Storage)}
	if cfg.DriveHealth.Source == config.DriveHealthSmartctl {
		results = append(results, checkPin(ctx, "smartctl version", func(ctx context.Context) error {
			if cfg.Smartctl.Socket != "" {
				return smartctl.RemoteCheckVersion(ctx, cfg.Smartctl)
			}
			return smartctl.CheckVersion(ctx, cfg.Smartctl)
		}))
	}
	results = append(results, checkStorage(ctx, cfg))
	if cfg.Viewer != (config.Viewer{}) {
		results = append(results, checkViewer(ctx, cfg.Viewer))
	}
	if cfg.Offsite.Enabled() {
		results = append(results, checkOffsite(ctx, cfg.Offsite)...)
	}
	if cfg.IPhonePhotos.Enabled() {
		results = append(results, checkDir("iphone photos inbox", cfg.IPhonePhotos.Inbox))
	}
	for _, l := range cfg.Files.Locations {
		results = append(results, checkDir("files location", l.Path))
	}
	return append(results, checkIPhoneBackupDirs(cfg)...)
}

// checkViewer checks the viewer the agent keeps in step: its API key is saved
// here, Immich answers with it, it grants what the agent needs, and a library
// there imports Photos/.
func checkViewer(ctx context.Context, cfg config.Viewer) Result {
	const name = "viewer"
	path, err := viewer.KeyPath()
	if err != nil {
		return Result{Name: name, Err: err}
	}
	key, err := viewer.LoadKey(path)
	if errors.Is(err, viewer.ErrNoKey) {
		return Result{Name: name, Err: fmt.Errorf("%w: create one in Immich with %s, then run \"homecloud viewer key --set\"",
			err, strings.Join(viewer.Permissions, ", "))}
	}
	if err != nil {
		return Result{Name: name, Err: err}
	}
	client := viewer.New(cfg, key)
	missing, err := client.MissingPermissions(ctx)
	switch {
	case err != nil:
		return Result{Name: name, Err: err}
	case len(missing) > 0:
		return Result{Name: name, Err: fmt.Errorf("the API key lacks %s: create one that grants it", strings.Join(missing, ", "))}
	}
	if _, err := client.PhotosLibraries(ctx, cfg.PhotosPath); err != nil {
		return Result{Name: name, Err: err}
	}
	return Result{Name: name, Detail: cfg.URL}
}

// checkOffsite checks the off-site copy without reaching it, so that doctor
// needs no network: restic (and rclone) at their pinned versions, and
// the per-user state folder holding the password and rclone's configuration
// private to this account. rclone rewrites its configuration when it renews
// its token, so the folder's permissions are what protects it. A password or
// configuration not created yet is a setup step, as the off-site job reports.
func checkOffsite(ctx context.Context, cfg config.Offsite) []Result {
	var results []Result
	for _, pin := range restic.Pins(cfg) {
		results = append(results, checkPin(ctx, pin.Name+" version", pin.Check))
	}
	repo, err := restic.Configured(cfg)
	if err != nil {
		return append(results, Result{Name: "off-site copy", Err: err})
	}
	results = append(results, checkPrivate("off-site secrets access", filepath.Dir(repo.PasswordFile)))
	secrets := map[string]string{"off-site password": repo.PasswordFile}
	if repo.RcloneConfig != "" {
		secrets["rclone config"] = repo.RcloneConfig
	}
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		path := secrets[name]
		switch _, err := os.Stat(path); {
		case errors.Is(err, fs.ErrNotExist):
			results = append(results, Result{Name: name, Detail: path + ` (not created yet: see README, "Off-site copy")`})
		case err != nil:
			results = append(results, Result{Name: name, Err: err})
		default:
			results = append(results, Result{Name: name, Detail: path})
		}
	}
	return results
}

// Err joins the failures in results, or returns nil when all passed.
func Err(results []Result) error {
	var errs []error
	for _, r := range results {
		if r.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, r.Err))
		}
	}
	return errors.Join(errs...)
}

// Failed names the checks in results that failed, each once.
func Failed(results []Result) []string {
	var names []string
	for _, r := range results {
		if !r.OK() && !slices.Contains(names, r.Name) {
			names = append(names, r.Name)
		}
	}
	return names
}

func checkDir(name, path string) Result {
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return Result{Name: name, Err: err}
	case !info.IsDir():
		return Result{Name: name, Err: fmt.Errorf("%s is not a directory", path)}
	default:
		return Result{Name: name, Detail: path}
	}
}

func checkArchive(s config.Storage) Result {
	if err := archive.Check(s.Root, s.ArchiveID); err != nil {
		return Result{Name: "archive", Err: err}
	}
	return Result{Name: "archive", Detail: s.ArchiveID}
}

// checkPrivate reports whether a folder holding the library or its records is
// the current user's alone (platform.CheckPrivate). The agent makes it so when
// it starts, or when it creates the folder; doctor only reports.
func checkPrivate(name, dir string) Result {
	err := platform.CheckPrivate(dir)
	if err == nil {
		return Result{Name: name, Detail: dir + " (this account only)"}
	}
	if _, statErr := os.Stat(dir); errors.Is(statErr, fs.ErrNotExist) {
		return Result{Name: name, Detail: dir + " (not created yet)"}
	}
	return Result{Name: name, Err: fmt.Errorf("%w; the agent restricts it when it starts", err)}
}

func checkSpace(s config.Storage) Result {
	space, err := platform.CheckFreeSpace(s.Root, s.MinFreePercent)
	detail := fmt.Sprintf("%.1f%% free (%.0f of %.0f GB)", space.FreePercent(), float64(space.Free)/1e9, float64(space.Total)/1e9)
	return Result{Name: "free space", Detail: detail, Err: err}
}

// checkStorage finds the drives (and md arrays) holding the archive and reads
// their health once, as the agent does after every sync. In a container it
// shows a drive that was not passed in or a capability that is missing.
func checkStorage(ctx context.Context, cfg *config.Config) Result {
	r := health.Check(ctx, func() (platform.Storage, error) { return platform.StorageOf(cfg.Storage.Root) },
		health.ReaderFor(cfg), time.Now())
	names := make([]string, 0, len(r.Drives)+len(r.Arrays))
	for _, d := range r.Drives {
		names = append(names, d.Name)
	}
	for _, a := range r.Arrays {
		names = append(names, fmt.Sprintf("%s (%s, %s)", a.Name, a.Level, a.ArrayState))
	}
	if r.State != health.StateOK {
		return Result{Name: "drive health", Err: fmt.Errorf("%s: %s", r.State, strings.Join(r.Reasons, "; "))}
	}
	return Result{Name: "drive health", Detail: "healthy: " + strings.Join(names, ", ")}
}

func checkPin(ctx context.Context, name string, check func(context.Context) error) Result {
	if err := check(ctx); err != nil {
		return Result{Name: name, Err: err}
	}
	return Result{Name: name, Detail: "pinned version present"}
}

// checkKeiConfig reports whether kei's configuration matches homecloud's
// settings. Only the agent writes it (at startup), so doctor stays read-only.
func checkKeiConfig(cfg *config.Config) Result {
	err := kei.ConfigCurrent(cfg)
	if errors.Is(err, fs.ErrNotExist) {
		// A fresh install: nothing is wrong, the agent writes it on its first start.
		return Result{Name: "kei config", Detail: cfg.Kei.Config + " (not written yet; the agent writes it when it starts)"}
	}
	if err != nil {
		return Result{Name: "kei config", Err: err}
	}
	return Result{Name: "kei config", Detail: cfg.Kei.Config}
}

// checkBackupVolume requires ledger snapshots to live off the archive's volume;
// a copy on the archive drive would be lost together with it. The directory
// itself is created by the first backup, so its nearest existing ancestor
// decides the volume.
func checkBackupVolume(cfg *config.Config) Result {
	const name = "ledger backups"
	dir := cfg.Backup.Dir
	for {
		if _, err := os.Stat(dir); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return Result{Name: name, Err: err}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return Result{Name: name, Err: fmt.Errorf("no part of %s exists", cfg.Backup.Dir)}
		}
		dir = parent
	}
	same, err := platform.SameVolume(dir, cfg.Storage.Root)
	if err != nil {
		return Result{Name: name, Err: err}
	}
	if same {
		return Result{Name: name, Err: fmt.Errorf("backup.dir %s is on the archive's drive; it must be on another drive", cfg.Backup.Dir)}
	}
	return Result{Name: name, Detail: cfg.Backup.Dir}
}

// checkIPhoneBackupDirs reports each configured iPhone backup directory. A
// directory that does not exist yet is normal before the first backup: Apple's
// tool creates it then.
func checkIPhoneBackupDirs(cfg *config.Config) []Result {
	out := make([]Result, 0, len(cfg.IPhoneBackup.Dirs))
	for _, dir := range cfg.IPhoneBackup.Dirs {
		info, err := os.Stat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			out = append(out, Result{Name: "iphone backups", Detail: dir + " (no backup yet; created by the first backup)"})
		case err != nil:
			out = append(out, Result{Name: "iphone backups", Err: err})
		case !info.IsDir():
			out = append(out, Result{Name: "iphone backups", Err: fmt.Errorf("%s is not a directory", dir)})
		default:
			out = append(out, Result{Name: "iphone backups", Detail: dir})
		}
	}
	if in := cfg.IPhoneBackup.Incoming; in != "" {
		out = append(out, checkIncoming(in), checkPushKey())
	}
	return out
}

// checkPushKey reports this computer's push key, without which pushed
// backups wait in incoming. A key not created yet is a setup step, not a
// failure: in a container it is created with the agent running.
func checkPushKey() Result {
	const name = "iphone push key"
	path, err := iphonecopy.PushKeyPath()
	if err != nil {
		return Result{Name: name, Err: err}
	}
	switch _, err := iphonecopy.LoadPushKey(path); {
	case errors.Is(err, iphonecopy.ErrNoPushKey):
		return Result{Name: name, Detail: "not created yet: run \"homecloud iphone push-key\" here, then \"homecloud iphone push-key --set\" on the computer that pushes"}
	case err != nil:
		return Result{Name: name, Err: err}
	}
	return Result{Name: name, Detail: path}
}

// checkIncoming checks the folder backups are pushed to: it must exist (the
// share is mounted) and take files, because the agent removes each push it
// takes in.
func checkIncoming(dir string) Result {
	const name = "iphone incoming"
	info, err := os.Stat(dir)
	switch {
	case err != nil:
		return Result{Name: name, Err: err}
	case !info.IsDir():
		return Result{Name: name, Err: fmt.Errorf("%s is not a directory", dir)}
	}
	probe, err := os.CreateTemp(dir, ".homecloud-doctor-*")
	if err != nil {
		return Result{Name: name, Err: fmt.Errorf("%s does not take files: %w", dir, err)}
	}
	if err := errors.Join(probe.Close(), os.Remove(probe.Name())); err != nil {
		return Result{Name: name, Err: fmt.Errorf("remove the probe file in %s: %w", dir, err)}
	}
	return Result{Name: name, Detail: dir + " (pushed backups arrive here)"}
}
