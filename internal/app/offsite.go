package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/archive"
	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/drive"
	"github.com/vasilistotskas/homecloud/internal/iphonecopy"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/logging"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/restic"
)

// OffsiteRunKind is the ledger run kind of an off-site copy run.
const OffsiteRunKind = "offsite"

// offsiteTag marks the snapshots the agent takes.
const offsiteTag = "homecloud"

// OffsiteReport.Outcome values.
const (
	// OffsiteOutcomeOK: a snapshot was taken, the rotating check and every
	// sampled file passed.
	OffsiteOutcomeOK = "ok"
	// OffsiteOutcomeDamaged: the snapshot was taken, but the check found
	// damage in the repository or a sampled file did not match.
	OffsiteOutcomeDamaged = "damaged"
	// OffsiteOutcomeIncomplete: the upload ran for offsite.max_duration and
	// stopped; the next run continues it.
	OffsiteOutcomeIncomplete = "incomplete"
	// OffsiteOutcomeNoRepository: the repository does not exist yet.
	OffsiteOutcomeNoRepository = "no_repository"
	// OffsiteOutcomeWrongPassword: the password does not open the repository.
	OffsiteOutcomeWrongPassword = "wrong_password"
	// OffsiteOutcomeLocked: another restic process holds the repository.
	OffsiteOutcomeLocked = "locked"
	// OffsiteOutcomeArchiveUnavailable: the archive volume is missing or replaced.
	OffsiteOutcomeArchiveUnavailable = "archive_unavailable"
	// OffsiteOutcomeError: the run could not do its work.
	OffsiteOutcomeError = "error"
)

// Alert keys of the off-site copy's throttled alerts.
const (
	alertOffsite      = "offsite"
	alertOffsiteStale = "offsite-stale"
	// alertOffsiteFiles: a Files folder could not be copied;
	// alertOffsiteFilesStale: none of their copies was whole for too long.
	alertOffsiteFiles      = "offsite-files"
	alertOffsiteFilesStale = "offsite-files-stale"
)

// OffsiteReport is recorded as the detail of each off-site copy run.
type OffsiteReport struct {
	Outcome string `json:"outcome"`
	// SnapshotID is the snapshot this run took; empty when it took none.
	SnapshotID string `json:"snapshot_id,omitempty"`
	// The backup: files new, changed and unchanged since the last snapshot,
	// bytes uploaded (after compression), and the files and bytes it holds.
	FilesNew        uint64 `json:"files_new"`
	FilesChanged    uint64 `json:"files_changed"`
	FilesUnmodified uint64 `json:"files_unmodified"`
	BytesUploaded   uint64 `json:"bytes_uploaded"`
	TotalFiles      uint64 `json:"total_files"`
	TotalBytes      uint64 `json:"total_bytes"`
	// BackupErrors are restic's messages about files it could not read.
	BackupErrors []string `json:"backup_errors,omitempty"`
	// PercentDone and BytesDone are how far an upload stopped at its time
	// limit got through the archive (restic's latest progress report).
	PercentDone float64 `json:"percent_done,omitempty"`
	BytesDone   uint64  `json:"bytes_done,omitempty"`
	// CheckSubset is the part of the repository's data read back this run
	// ("n/t"); empty when the check did not run.
	CheckSubset string `json:"check_subset,omitempty"`
	// CheckErrors counts the damage the check found; BrokenPacks names the
	// damaged pack files and CheckMessages are restic's words.
	CheckErrors   int64    `json:"check_errors,omitempty"`
	BrokenPacks   []string `json:"broken_packs,omitempty"`
	CheckMessages []string `json:"check_messages,omitempty"`
	// Sample is the files restored from the snapshot and compared with the ledger.
	Sample OffsiteSample `json:"sample"`
	Error  string        `json:"error,omitempty"`
}

// OffsiteSample counts the files a run restored from its snapshot.
type OffsiteSample struct {
	Checked int `json:"checked"`
	Matched int `json:"matched"`
	// Mismatched files differed from the ledger's SHA-256 or were missing
	// from the snapshot; each is recorded as an offsite_mismatch event.
	Mismatched int `json:"mismatched"`
	// Errored files could not be restored this time; they come first again.
	Errored  int      `json:"errored"`
	Failures []string `json:"failures,omitempty"`
}

// ParseOffsiteReport decodes the detail recorded for a finished off-site run.
func ParseOffsiteReport(detail string) (OffsiteReport, error) {
	var rep OffsiteReport
	if err := json.Unmarshal([]byte(detail), &rep); err != nil {
		return OffsiteReport{}, fmt.Errorf("decode off-site report: %w", err)
	}
	return rep, nil
}

// OffsiteSources are what each snapshot holds, and what it leaves out:
// storage.root without derived and in-progress data and without the live
// ledger, whose consistent copies are in backup.dir (the ledger backup job
// runs before this one). The list never changes between runs, so restic
// compares each snapshot with the last and reads only changed files.
func OffsiteSources(cfg *config.Config) (paths, excludes []string) {
	root := cfg.Storage.Root
	paths = []string{root, cfg.Backup.Dir}
	excludes = []string{
		filepath.Dir(ThumbnailDir(cfg)), // .cache
		filepath.Join(root, LedgerFile),
		filepath.Join(root, LedgerFile+"-wal"),
		filepath.Join(root, LedgerFile+"-shm"),
		filepath.Join(root, drive.Dir, drive.PartialDir),
		filepath.Join(root, IPhoneCopiesFolder, iphonecopy.PartialPrefix+"*"),
		archive.Path(phonePartialDir).In(root),
	}
	return paths, excludes
}

// copyOffsite takes a snapshot of the archive in the off-site repository,
// reads back the next part of the repository's data, and restores a sample
// of archived files from the snapshot to compare them with the ledger.
func (a *Agent) copyOffsite(ctx context.Context) (any, bool) {
	rep := OffsiteReport{Outcome: OffsiteOutcomeError}
	fail := func(outcome string, err error) (any, bool) {
		rep.Outcome, rep.Error = outcome, err.Error()
		if outcome == OffsiteOutcomeIncomplete {
			a.log.InfoContext(ctx, "off-site upload stopped at its time limit; the next run continues it", "err", err)
			return rep, false
		}
		a.log.ErrorContext(ctx, "off-site copy not made; tried again next cycle", "outcome", outcome, "err", err)
		a.alertOffsiteFailed(ctx, outcome)
		return rep, false
	}
	if err := a.checkArchive(); err != nil {
		return fail(OffsiteOutcomeArchiveUnavailable, fmt.Errorf("archive volume: %w", err))
	}
	repo, err := a.openOffsite(ctx)
	if err != nil {
		return fail(offsiteOutcome(err), err)
	}

	paths, excludes := OffsiteSources(a.cfg)
	// One limit for the upload, then one for proving it, so that a transfer
	// that hangs never holds up the photo syncs for good.
	limit := a.cfg.Offsite.MaxDuration.Std()
	bctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	res, err := repo.Backup(bctx, offsiteTag, paths, excludes)
	sum := res.Summary
	rep.BackupErrors = res.Errors
	switch {
	case err != nil && ctx.Err() == nil && errors.Is(bctx.Err(), context.DeadlineExceeded):
		rep.PercentDone, rep.BytesDone = res.Progress.PercentDone, res.Progress.BytesDone
		rep.TotalFiles, rep.TotalBytes = res.Progress.TotalFiles, res.Progress.TotalBytes
		return fail(OffsiteOutcomeIncomplete, fmt.Errorf("the upload took longer than offsite.max_duration (%s); "+
			"restic keeps what it uploaded and the next run continues", limit))
	case err != nil:
		return fail(offsiteOutcome(err), err)
	}
	rep.SnapshotID, rep.FilesNew, rep.FilesChanged, rep.FilesUnmodified = sum.SnapshotID, sum.FilesNew, sum.FilesChanged, sum.FilesUnmodified
	rep.BytesUploaded, rep.TotalFiles, rep.TotalBytes = sum.DataAddedPacked, sum.TotalFilesProcessed, sum.TotalBytesProcessed
	a.log.InfoContext(ctx, "off-site snapshot taken", "snapshot", sum.SnapshotID, "files_new", sum.FilesNew,
		"files_changed", sum.FilesChanged, "bytes_uploaded", sum.DataAddedPacked, "duration_s", sum.TotalDuration)

	if rep.CheckSubset, err = a.nextOffsiteSubset(ctx); err != nil {
		return fail(OffsiteOutcomeError, err)
	}
	cctx, cancelCheck := context.WithTimeout(ctx, limit)
	defer cancelCheck()
	// unproven explains a check or sample that ran out of time.
	unproven := func(err error) error {
		if ctx.Err() == nil && cctx.Err() != nil {
			return fmt.Errorf("checking the copy took longer than offsite.max_duration (%s): raise it, or raise offsite.read_parts so each run reads less: %w", limit, err)
		}
		return err
	}
	check, checkMsgs, err := repo.Check(cctx, rep.CheckSubset)
	if err != nil {
		return fail(offsiteOutcome(err), unproven(err))
	}
	rep.CheckErrors, rep.BrokenPacks, rep.CheckMessages = check.NumErrors, check.BrokenPacks, checkMsgs

	if err := a.sampleOffsite(cctx, repo, sum.SnapshotID, &rep.Sample); err != nil {
		return fail(OffsiteOutcomeError, unproven(err))
	}
	damaged := rep.CheckErrors > 0 || len(rep.BrokenPacks) > 0 || rep.Sample.Mismatched > 0
	rep.Outcome = OffsiteOutcomeOK
	if damaged {
		rep.Outcome = OffsiteOutcomeDamaged
		a.log.ErrorContext(ctx, "the off-site copy is damaged", "check_errors", rep.CheckErrors,
			"broken_packs", rep.BrokenPacks, "check_messages", rep.CheckMessages, "sample_mismatched", rep.Sample.Mismatched)
		a.alerts.Event(ctx, notify.Msg{
			Title: "homecloud: off-site copy damaged",
			Body: fmt.Sprintf("Reading back the off-site copy found %d problem(s) in the repository and %d file(s) that do not match the archive. "+
				"Keep everything in iCloud until it is repaired. The app shows the details.", rep.CheckErrors, rep.Sample.Mismatched),
			Priority: notify.PriorityUrgent,
			Tags:     []string{"rotating_light"},
		})
	}
	a.log.InfoContext(ctx, "off-site copy checked", "subset", rep.CheckSubset, "check_errors", rep.CheckErrors,
		"sampled", rep.Sample.Checked, "matched", rep.Sample.Matched, "mismatched", rep.Sample.Mismatched,
		"errored", rep.Sample.Errored)
	if !damaged && rep.Sample.Errored > 0 {
		// Nothing is known to be wrong, but nothing was proven either.
		return fail(OffsiteOutcomeError, fmt.Errorf("%d sampled file(s) could not be restored", rep.Sample.Errored))
	}
	return rep, !damaged
}

// openOffsite is the off-site repository, ready for a run: the pinned restic
// and rclone are there, and no stale lock is left.
func (a *Agent) openOffsite(ctx context.Context) (restic.Repo, error) {
	repo, err := a.offsiteRepo()
	if err != nil {
		return restic.Repo{}, err
	}
	for _, pin := range restic.Pins(a.cfg.Offsite) {
		if err := pin.Check(ctx); err != nil {
			return restic.Repo{}, err //nolint:wrapcheck // the pin's error names the tool
		}
	}
	// A run cut short (the time limit, a shutdown) leaves its lock behind,
	// which would make the check refuse; restic removes only stale locks.
	if err := repo.Unlock(ctx); err != nil {
		return restic.Repo{}, err //nolint:wrapcheck // restic's own error names the command
	}
	return repo, nil
}

// alertOffsiteFailed tells that a run ended with outcome before it copied
// anything whole.
func (a *Agent) alertOffsiteFailed(ctx context.Context, outcome string) {
	a.alerts.Lasting(ctx, alertOffsite, notify.Msg{
		Title:    "homecloud: off-site copy failed",
		Body:     offsiteAdvice(outcome),
		Priority: notify.PriorityHigh,
		Tags:     []string{"warning"},
	})
}

// offsiteOutcome classifies an error restic returned.
func offsiteOutcome(err error) string {
	switch {
	case errors.Is(err, restic.ErrNoRepository):
		return OffsiteOutcomeNoRepository
	case errors.Is(err, restic.ErrWrongPassword):
		return OffsiteOutcomeWrongPassword
	case errors.Is(err, restic.ErrLocked):
		return OffsiteOutcomeLocked
	default:
		return OffsiteOutcomeError
	}
}

// offsiteAdvice is what a failed run's alert tells the owner: it names no
// file, path or account.
func offsiteAdvice(outcome string) string {
	switch outcome {
	case OffsiteOutcomeNoRepository:
		return "The off-site repository does not exist. Run: homecloud offsite init"
	case OffsiteOutcomeWrongPassword:
		return "The off-site password no longer opens the repository. Restore it from your password manager into homecloud's state folder."
	case OffsiteOutcomeLocked:
		return "Another restic process holds the off-site repository; it is tried again next cycle."
	case OffsiteOutcomeArchiveUnavailable:
		return "The archive drive is not available, so nothing was copied off-site."
	default:
		return "The off-site copy could not be updated; it is tried again next cycle. See logs."
	}
}

// nextOffsiteSubset is the part of the repository's data this run reads
// back: the one after the last run's, so offsite.read_parts runs read all of
// it. A changed read_parts starts again at the first part.
func (a *Agent) nextOffsiteSubset(ctx context.Context) (string, error) {
	parts := a.cfg.Offsite.ReadParts
	last, err := a.db.LastFinishedRunWith(ctx, OffsiteRunKind, "check_subset")
	switch {
	case errors.Is(err, ledger.ErrNotFound):
		return fmt.Sprintf("1/%d", parts), nil
	case err != nil:
		return "", err
	}
	rep, err := ParseOffsiteReport(last.Detail)
	if err != nil {
		return "", err
	}
	// A part from another read_parts (or none readable) starts at the first.
	if part, ok := subsetPart(rep.CheckSubset, parts); ok {
		return fmt.Sprintf("%d/%d", part%parts+1, parts), nil
	}
	return fmt.Sprintf("1/%d", parts), nil
}

// subsetPart reads the part n of a subset "n/t" whose t is parts.
func subsetPart(subset string, parts int) (int, bool) {
	n, t, ok := strings.Cut(subset, "/")
	if !ok {
		return 0, false
	}
	part, perr := strconv.Atoi(n)
	total, terr := strconv.Atoi(t)
	return part, perr == nil && terr == nil && total == parts && part >= 1 && part <= parts
}

// offsiteFile is one sampled file: its target, absolute path, expected
// SHA-256, and what an offsite_mismatch event shows for it.
type offsiteFile struct {
	target ledger.OffsiteTarget
	path   string
	sha256 string
	detail map[string]any
}

// sampleOffsite restores, from snapshot, the Photos and iCloud Drive files
// checked longest ago (offsite.sample_files of each) and one file of the
// iPhone backup copy checked longest ago, and compares each with the ledger.
func (a *Agent) sampleOffsite(ctx context.Context, repo restic.Repo, snapshot string, rep *OffsiteSample) error {
	files, err := a.offsiteSampleFiles(ctx)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("off-site sample: %w", err)
		}
		rep.Checked++
		rel, relErr := filepath.Rel(a.cfg.Storage.Root, f.path)
		if relErr != nil {
			rel = f.path
		}
		rel = filepath.ToSlash(rel)
		reason, err := a.restoreAndCompare(ctx, repo, snapshot, f)
		switch {
		case err != nil:
			rep.Errored++
			rep.Failures = appendFailure(rep.Failures, rel+": "+err.Error())
			a.log.ErrorContext(ctx, "off-site sample not restored; checked first next run", "file", rel, "err", err)
		case reason != "":
			rep.Mismatched++
			rep.Failures = appendFailure(rep.Failures, rel+": "+reason)
			a.log.ErrorContext(ctx, "off-site copy of a file does not match the archive", "file", rel, "reason", reason)
			if err := a.db.RecordOffsiteMismatch(ctx, f.target, snapshot, rel, reason, f.detail, a.now()); err != nil {
				return err
			}
		default:
			rep.Matched++
			if err := a.db.RecordOffsiteChecked(ctx, f.target, a.now()); err != nil {
				return err
			}
		}
	}
	return nil
}

// appendFailure keeps at most maxOffsiteFailures messages.
func appendFailure(list []string, msg string) []string {
	if len(list) < maxOffsiteFailures {
		return append(list, msg)
	}
	return list
}

// maxOffsiteFailures bounds the failures one report keeps.
const maxOffsiteFailures = 20

// restoreAndCompare streams f from snapshot through SHA-256. It returns why
// the file does not match (missing from the snapshot, or another hash), ""
// when it matches, or an error when it could not be restored.
func (a *Agent) restoreAndCompare(ctx context.Context, repo restic.Repo, snapshot string, f offsiteFile) (string, error) {
	inSnapshot, err := platform.SnapshotPath(f.path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	switch err := repo.Dump(ctx, snapshot, inSnapshot, h); {
	case errors.Is(err, restic.ErrNotFound):
		return "missing from the off-site snapshot", nil
	case err != nil:
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, f.sha256) {
		return fmt.Sprintf("SHA-256 %s, the ledger records %s", got, f.sha256), nil
	}
	return "", nil
}

// offsiteSampleFiles picks this run's sample.
func (a *Agent) offsiteSampleFiles(ctx context.Context) ([]offsiteFile, error) {
	n := a.cfg.Offsite.SampleFiles
	var out []offsiteFile
	photos, err := a.db.OffsitePhotos(ctx, n)
	if err != nil {
		return nil, err
	}
	for _, p := range photos {
		out = append(out, offsiteFile{target: ledger.OffsiteTarget{Key: p.Key}, path: p.LocalPath.In(a.cfg.Storage.Root), sha256: p.SHA256})
	}
	driveFiles, err := a.db.OffsiteDriveFiles(ctx, n)
	if err != nil {
		return nil, err
	}
	driveRoot := filepath.Join(a.cfg.Storage.Root, drive.Dir)
	for _, f := range driveFiles {
		name := filepath.FromSlash(f.LocalPath)
		if !filepath.IsLocal(name) {
			return nil, fmt.Errorf("the ledger names %q, which is not inside the iCloud Drive folder", f.LocalPath)
		}
		out = append(out, offsiteFile{
			target: ledger.OffsiteTarget{Key: ledger.Key{Library: ledger.DriveLibrary, AssetID: f.DriveWSID}},
			path:   filepath.Join(driveRoot, name), sha256: f.SHA256,
			detail: map[string]any{"path": f.ICloudPath},
		})
	}
	switch f, err := a.offsiteIPhoneFile(ctx); {
	case errors.Is(err, ledger.ErrNotFound):
	case err != nil:
		return nil, err
	default:
		out = append(out, f)
	}
	return out, nil
}

// offsiteIPhoneFile picks one file, at random, of the iPhone backup copy
// checked longest ago, with the SHA-256 its manifest records.
func (a *Agent) offsiteIPhoneFile(ctx context.Context) (offsiteFile, error) {
	c, err := a.db.OffsiteIPhoneCopy(ctx)
	if err != nil {
		return offsiteFile{}, err
	}
	arch, err := iphonecopy.Open(filepath.Join(a.cfg.Storage.Root, IPhoneCopiesFolder))
	if err != nil {
		return offsiteFile{}, err
	}
	defer arch.Close() //nolint:errcheck // read only
	snap := iphonecopy.Snapshot{UDID: c.UDID, Stamp: c.Stamp}
	m, err := arch.Manifest(snap)
	if err != nil {
		return offsiteFile{}, err
	}
	if len(m) == 0 {
		return offsiteFile{}, fmt.Errorf("the manifest of iPhone backup copy %s lists no file", snap.Dir())
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range m {
			if !yield(name) {
				return
			}
		}
	})
	name := names[rand.IntN(len(names))] //nolint:gosec // picking a sample, not a secret
	return offsiteFile{
		target: ledger.OffsiteTarget{UDID: c.UDID, Stamp: c.Stamp},
		path:   arch.Path(snap.Dir() + "/" + name), sha256: m[name].String(),
		detail: map[string]any{"device_name": c.DeviceName},
	}, nil
}

// alertOffsiteStale alerts when the off-site copy that runs of kind make had
// no good run for offsite.stale_after: since the last one, or, before the
// first, since the first run started.
func (a *Agent) alertOffsiteStale(ctx context.Context, kind, key, title, body string) {
	since, err := OffsiteFreshSince(ctx, a.db, kind)
	if err != nil {
		a.log.ErrorContext(ctx, "off-site copy age not checked", logging.KeyRunKind, kind, "err", err)
		return
	}
	if since.IsZero() || a.now().Sub(since) < a.cfg.Offsite.StaleAfter.Std() {
		return
	}
	a.alerts.Lasting(ctx, key, notify.Msg{Title: title, Body: body, Priority: notify.PriorityHigh, Tags: []string{"warning"}})
}

// OffsiteRuns reads the runs that date the off-site copy.
type OffsiteRuns interface {
	LastCompletedRun(ctx context.Context, kind string) (ledger.Run, error)
	LastOKRun(ctx context.Context, kind string) (ledger.Run, error)
	FirstRun(ctx context.Context, kind string) (ledger.Run, error)
}

// OffsiteFreshSince is when the off-site copy that runs of kind make was last
// current: the end of the last good run, else the start of the first one
// (zero before any).
func OffsiteFreshSince(ctx context.Context, db OffsiteRuns, kind string) (time.Time, error) {
	switch last, err := db.LastOKRun(ctx, kind); {
	case err == nil:
		return *last.FinishedAt, nil // successful runs are finished
	case !errors.Is(err, ledger.ErrNotFound):
		return time.Time{}, err
	}
	switch first, err := db.FirstRun(ctx, kind); {
	case err == nil:
		return first.StartedAt, nil
	case errors.Is(err, ledger.ErrNotFound):
		return time.Time{}, nil
	default:
		return time.Time{}, err
	}
}
