package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/alert"
	"github.com/vasilistotskas/homecloud/internal/archive"
	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/export"
	"github.com/vasilistotskas/homecloud/internal/health"
	"github.com/vasilistotskas/homecloud/internal/icloud"
	"github.com/vasilistotskas/homecloud/internal/iphonecopy"
	"github.com/vasilistotskas/homecloud/internal/kei"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/logging"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/policy"
	"github.com/vasilistotskas/homecloud/internal/restic"
	"github.com/vasilistotskas/homecloud/internal/thumbs"
	"github.com/vasilistotskas/homecloud/internal/viewer"
)

// Alert keys of lasting alerts.
const (
	alertSignIn = "sign-in"
	// alertKeiAccount: Apple reported an account state only the owner can
	// change (kei exit 4). alertKeiSync: kei failed otherwise.
	alertKeiAccount = "kei-account"
	alertKeiSync    = "kei-sync"
	// alertIngest: kei's manifest could not be read or recorded.
	alertIngest = "ingest"
	// alertVerifyUnread: new files could not be read or probed.
	alertVerifyUnread = "verify-unread"
	// alertStorage: a drive or array holding the archive is not healthy, or
	// its health cannot be read.
	alertStorage = "archive-storage"
	// alertDriveSync: iCloud Drive syncs keep failing.
	alertDriveSync = "drive-sync"
	// alertScrub: the integrity check could not run.
	alertScrub   = "scrub"
	alertVolume  = "archive-volume"
	alertLowDisk = "low-space"
	alertBackup  = "ledger-backup"
	// alertScrubUnread: a scrub could not read some archived files.
	alertScrubUnread = "scrub-unread"
	// alertIPhoneNone: no local iPhone backup exists at all.
	alertIPhoneNone = "iphone-backup-none"
	// alertIPhonePrefix + folder + "/" + state: one backup folder's problem.
	alertIPhonePrefix = "iphone-backup/"
	// alertIPhoneCheck: a configured backup directory could not be checked.
	alertIPhoneCheck = "iphone-backup-check"
	// alertIPhoneCopy + UDID: a device's backup could not be copied.
	alertIPhoneCopy = "iphone-copy/"
	// alertIPhoneCopyDamaged + UDID: a copy in the archive is damaged.
	alertIPhoneCopyDamaged = "iphone-copy-damaged/"
	// alertIPhonePush: a backup pushed from another computer was refused,
	// or the incoming folder could not be read.
	alertIPhonePush = "iphone-push"
	// alertCheckpoint: kei kept its iCloud checkpoint for
	// kei.checkpoint_alert_cycles syncs in a row.
	alertCheckpoint = "kei-checkpoint"
	// alertPhotosQuiet: nothing was added to iCloud Photos for longer than
	// icloud.quiet_after.
	alertPhotosQuiet = "photos-quiet"
)

// CycleRunKind is the ledger run kind of a sync cycle.
const CycleRunKind = "cycle"

// Agent runs the periodic sync → ingest → verify cycle.
type Agent struct {
	cfg    *config.Config
	db     *ledger.DB
	log    *slog.Logger
	alerts *alert.Alerts
	keiLog io.Writer
	now    func() time.Time
	// readStorage finds the drives (and md arrays) holding the archive, and
	// readDrive reads one drive's SMART data.
	readStorage func() (platform.Storage, error)
	readDrive   health.DriveReader
	// checkArchive confirms the configured archive is present at storage.root.
	checkArchive func() error
	// checkSpace reports the archive volume's space, wrapping
	// platform.ErrLowSpace below storage.min_free_percent.
	checkSpace func() (platform.Space, error)
	// renderer makes the library browser's thumbnails.
	renderer *thumbs.Renderer
	// icloudSession locates homecloud's saved iCloud session, and
	// icloudEndpoints are Apple's services it talks to.
	icloudSession   func() (string, error)
	icloudEndpoints icloud.Endpoints
	// pushKey locates the key pushed iPhone backups must be signed with.
	pushKey func() (string, error)
	// viewerKey locates the viewer's API key.
	viewerKey func() (string, error)
	// offsiteRepo is the off-site copy's repository ([offsite]).
	offsiteRepo func() (restic.Repo, error)

	hub     *Hub
	trigger chan struct{}
}

// NewAgent returns an idle agent. keiLog receives kei's own output.
func NewAgent(cfg *config.Config, db *ledger.DB, log *slog.Logger, n alert.Notifier, keiLog io.Writer,
	renderer *thumbs.Renderer, now func() time.Time,
) *Agent {
	return &Agent{
		cfg: cfg, db: db, log: log, keiLog: keiLog, renderer: renderer, now: now,
		alerts:       alert.New(db, n, log, cfg.Notify.RepeatEvery.Std(), now),
		readStorage:  func() (platform.Storage, error) { return platform.StorageOf(cfg.Storage.Root) },
		readDrive:    health.ReaderFor(cfg),
		checkArchive: func() error { return archive.Check(cfg.Storage.Root, cfg.Storage.ArchiveID) },
		checkSpace: func() (platform.Space, error) {
			return platform.CheckFreeSpace(cfg.Storage.Root, cfg.Storage.MinFreePercent)
		},
		icloudSession:   icloud.SessionPath,
		icloudEndpoints: icloud.AppleEndpoints,
		pushKey:         iphonecopy.PushKeyPath,
		viewerKey:       viewer.KeyPath,
		offsiteRepo:     func() (restic.Repo, error) { return restic.Configured(cfg.Offsite) },
		hub:             NewHub(),
		trigger:         make(chan struct{}, 1),
	}
}

// CheckArchive reports whether the configured archive volume is mounted at
// storage.root. Every cycle and scrub checks it first.
func (a *Agent) CheckArchive() error { return a.checkArchive() }

// Alerts tells the owner of what the API notices.
func (a *Agent) Alerts() *alert.Alerts { return a.alerts }

// Hub exposes the agent's live status.
func (a *Agent) Hub() *Hub { return a.hub }

// RequestCycle asks for a cycle as soon as possible: now when idle, or right
// after the maintenance job that is running. It reports false, and does
// nothing, when a cycle is already running or requested.
func (a *Agent) RequestCycle() bool {
	if st, _ := a.hub.Snapshot(); st.Phase.InCycle() {
		return false
	}
	select {
	case a.trigger <- struct{}{}:
		return true
	default:
		return false
	}
}

// CloseInterrupted records every run left unfinished by a previous agent
// process as failed. Only one agent runs at a time (platform.AcquireInstance),
// so a run still open at startup was interrupted: on Windows the agent is
// ended without notice at logoff or shutdown. Call it once, before Run: its
// failure is a failed start.
func (a *Agent) CloseInterrupted(ctx context.Context) error {
	runs, err := a.db.UnfinishedRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		var detail any
		switch r.Kind {
		case CycleRunKind:
			detail = CycleReport{KeiOutcome: KeiOutcomeInterrupted, Error: interruptedError}
		case ScrubRunKind:
			detail = ScrubReport{Error: interruptedError}
		case LedgerBackupRunKind:
			detail = LedgerBackupReport{Error: interruptedError}
		case IPhoneBackupRunKind:
			detail = IPhoneBackupReport{Error: interruptedError}
		case DriveSyncRunKind:
			detail = DriveSyncReport{Outcome: DriveOutcomeError, Error: interruptedError}
		case OffsiteRunKind:
			detail = OffsiteReport{Outcome: OffsiteOutcomeError, Error: interruptedError}
		case OffsiteFilesRunKind:
			detail = OffsiteFilesReport{Outcome: OffsiteOutcomeError, Error: interruptedError}
		default:
			return fmt.Errorf("run %d has unknown kind %q", r.ID, r.Kind)
		}
		if err := a.db.FinishRun(ctx, r.ID, false, detail, a.now()); err != nil {
			return err
		}
		a.log.WarnContext(ctx, "closed a run the previous agent process left unfinished",
			logging.KeyRun, r.ID, logging.KeyRunKind, r.Kind, "started", r.StartedAt)
	}
	return nil
}

// Run executes a cycle immediately, followed by any maintenance that is due
// (scrub, ledger backup), then again schedule.sync_interval later or as soon
// as one is requested, until ctx ends.
func (a *Agent) Run(ctx context.Context) error {
	interval := a.cfg.Schedule.SyncInterval.Std()
	for {
		a.alerts.Deliver(ctx) // what could not be sent before
		// Runs log their own failures (recordRun); the next cycle tries again.
		_ = a.Cycle(ctx)
		_ = a.maintain(ctx)
		if ctx.Err() != nil {
			return fmt.Errorf("agent stopped: %w", ctx.Err())
		}
		next := a.now().Add(interval)
		a.hub.update(func(s *Status) { s.NextCycleAt = next })
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("agent stopped: %w", ctx.Err())
		case <-timer.C:
		case <-a.trigger:
			timer.Stop()
		}
	}
}

// CycleReport is recorded as the detail of each cycle run.
type CycleReport struct {
	KeiOutcome string `json:"kei_outcome"`
	// Checkpoint is nil when kei wrote no report for the cycle's sync.
	Checkpoint *Checkpoint        `json:"checkpoint,omitempty"`
	Ingested   ledger.IngestStats `json:"ingested"`
	// Phone is what the iPhone sent by itself ([iphone_photos]).
	Phone    IntakeStats `json:"phone,omitzero"`
	Verified VerifyStats `json:"verified"`
	Error    string      `json:"error,omitempty"`
}

// CycleCheckpointField is CycleReport.Checkpoint's name in the ledger.
const CycleCheckpointField = "checkpoint"

// Checkpoint is whether kei's sync kept its previous iCloud checkpoint (sync
// token) instead of saving a new one, as kei's report says. The reasons are
// kei's own words, recorded as kei wrote them.
type Checkpoint struct {
	Blocked bool `json:"blocked"`
	// BlockedCycles counts the syncs in a row, this one included, that kept
	// the checkpoint; 0 when this one saved it. Cycles in which kei wrote no
	// report neither count nor reset it.
	BlockedCycles int    `json:"blocked_cycles"`
	Reason        string `json:"reason,omitempty"`
	// Source is who kei says caused it: "kei", "icloud" or "unknown".
	Source      string `json:"source,omitempty"`
	Explanation string `json:"explanation,omitempty"`
	Zone        string `json:"zone,omitempty"`
	// FullEnumerationReason is set when the sync listed the whole library
	// instead of the changes since the checkpoint, and says why.
	FullEnumerationReason string `json:"full_enumeration_reason,omitempty"`
}

// CycleReport.KeiOutcome values for cycles in which kei did not report one.
const (
	// KeiOutcomeError: kei could not run or exited with an unexpected code.
	KeiOutcomeError = "error"
	// KeiOutcomeLowSpace: the download was skipped because the archive volume
	// is below storage.min_free_percent.
	KeiOutcomeLowSpace = "skipped_low_space"
	// KeiOutcomeArchiveUnavailable: the cycle stopped before downloading
	// because the configured archive volume was missing or replaced.
	KeiOutcomeArchiveUnavailable = "archive_unavailable"
	// KeiOutcomeInterrupted: the agent stopped before the cycle finished.
	KeiOutcomeInterrupted = "interrupted"
)

// interruptedError is the error recorded on runs the agent never finished.
const interruptedError = "interrupted: the agent stopped before this run finished"

// Cycle performs one kei sync followed by ingest and verification and records
// the run in the ledger.
func (a *Agent) Cycle(ctx context.Context) error {
	defer a.setPhase(PhaseIdle)
	return a.recordRun(ctx, CycleRunKind, func(ctx context.Context) (any, bool, error) {
		rep, err := a.cycle(ctx)
		if err != nil {
			rep.Error = err.Error()
		}
		// Files that could not be checked (rep.Verified.Errored) are retried
		// next cycle, but this cycle did not verify everything it should have.
		return rep, err == nil && rep.Verified.Mismatched == 0 && rep.Verified.Errored == 0 &&
			rep.Phone.Failed == 0 && rep.Phone.Unknown == 0, err
	})
}

// recordRun records a run of kind in the ledger around do, and logs when it
// started and how it ended, with its error. do gets a context that names the
// run in every line logged with it (package logging).
func (a *Agent) recordRun(ctx context.Context, kind string, do func(context.Context) (report any, ok bool, err error)) error {
	started := a.now()
	id, err := a.db.StartRun(ctx, kind, started)
	if err != nil {
		a.log.ErrorContext(ctx, "run not started: the ledger did not record it", logging.KeyRunKind, kind, "err", err)
		return err
	}
	ctx = logging.WithRun(ctx, id, kind)
	a.log.InfoContext(ctx, "run started")
	rep, ok, err := do(ctx)
	stopping := ctx.Err() != nil
	// Record the outcome even when ctx was cancelled mid-run.
	ctx = context.WithoutCancel(ctx)
	err = errors.Join(err, a.db.FinishRun(ctx, id, ok, rep, a.now()))
	attrs := []any{"ok", ok, "duration_ms", a.now().Sub(started).Milliseconds()}
	switch {
	case stopping:
		a.log.WarnContext(ctx, "run finished: the agent is stopping", append(attrs, "err", err)...)
	case err != nil:
		a.log.ErrorContext(ctx, "run finished", append(attrs, "err", err)...)
	case !ok:
		a.log.WarnContext(ctx, "run finished", attrs...)
	default:
		a.log.InfoContext(ctx, "run finished", attrs...)
	}
	return err
}

func (a *Agent) setPhase(p Phase) {
	started := a.now()
	if p == PhaseIdle {
		started = time.Time{}
	}
	a.hub.update(func(s *Status) { s.Phase, s.PhaseStartedAt = p, started })
}

// cycle does the work. kei problems do not skip ingest/verify: the manifest
// stays authoritative for what is on disk.
func (a *Agent) cycle(ctx context.Context) (CycleReport, error) {
	var (
		errs []error
		rep  CycleReport
	)

	// Fail closed: nothing runs against a missing or different archive volume.
	if err := a.checkArchive(); err != nil {
		a.alerts.Lasting(ctx, alertVolume, notify.Msg{
			Title:    "homecloud: archive drive not available",
			Body:     "The configured archive drive is missing or a different drive is mounted there. Nothing is downloaded, checked or deleted until it is back.",
			Priority: notify.PriorityUrgent,
			Tags:     []string{"rotating_light"},
		})
		rep.KeiOutcome = KeiOutcomeArchiveUnavailable
		// Nothing may be called safe on the last reading of a drive that is gone.
		a.hub.SetStorage(health.Report{
			State: health.StateUnavailable, Reasons: []string{"the archive drive is not available"}, CheckedAt: a.now(),
		})
		return rep, fmt.Errorf("archive volume: %w", err)
	}

	a.setPhase(PhaseDownloading)
	// A repair that cannot be prepared waits; the rest of the cycle runs.
	if err := a.prepareRepairs(ctx); err != nil {
		errs = append(errs, fmt.Errorf("repairs: %w", err))
	}
	outcome, report, err := a.download(ctx)
	keiErr := err
	if report != nil {
		cp, cpErr := a.checkpoint(ctx, report.Stats)
		rep.Checkpoint = cp
		if cpErr != nil {
			errs = append(errs, cpErr)
		}
	}
	switch {
	case errors.Is(err, platform.ErrLowSpace):
		// Below storage.min_free_percent: archive what is on disk, download nothing new.
		a.alerts.Lasting(ctx, alertLowDisk, notify.Msg{
			Title:    "homecloud: archive drive almost full",
			Body:     "Free space is below the configured minimum, so new photos are not downloaded. Existing files are still checked.",
			Priority: notify.PriorityHigh,
			Tags:     []string{"warning"},
		})
		a.log.WarnContext(ctx, "photos not downloaded: the archive drive is below its free-space minimum", "err", err)
	case err != nil:
		errs = append(errs, fmt.Errorf("kei sync: %w", err))
		a.alerts.Lasting(ctx, alertKeiSync, notify.Msg{Title: "homecloud: download failed", Body: "kei sync exited unexpectedly; see logs. It is tried again at every sync.", Priority: notify.PriorityHigh, Tags: []string{"warning"}})
	case outcome == kei.OutcomeAuthRequired:
		a.alertAuth(ctx)
	case outcome == kei.OutcomeAuthTerminal:
		a.alerts.Lasting(ctx, alertKeiAccount, notify.Msg{Title: "homecloud: Apple account needs attention", Body: "Apple reported an account state that needs you (kei exit 4). Run kei login and check appleid.apple.com.", Priority: notify.PriorityUrgent, Tags: []string{"rotating_light"}})
	case outcome == kei.OutcomePartial, outcome == kei.OutcomeOK:
		// Failed assets are retried next cycle; download logged which.
	}
	// Only a sync that listed every change in iCloud says whether anything was
	// added there; a failed or partial listing judges nothing.
	listed := err == nil && (outcome == kei.OutcomeOK || outcome == kei.OutcomePartial) &&
		report != nil && report.ListedCompletely()
	switch {
	case err == nil:
		rep.KeiOutcome = outcome.String()
	case errors.Is(err, platform.ErrLowSpace):
		rep.KeiOutcome = KeiOutcomeLowSpace
	default:
		rep.KeiOutcome = KeiOutcomeError
	}

	a.setPhase(PhaseIngesting)
	ingested, err := Ingest(ctx, a.cfg, a.db, a.now())
	rep.Ingested = ingested
	if err != nil {
		if ctx.Err() == nil {
			a.alerts.Lasting(ctx, alertIngest, notify.Msg{
				Title:    "homecloud: photos are not being checked",
				Body:     "What kei downloaded could not be read or recorded, so new photos are neither checked nor added to the archive's records. It is tried again at every sync. See logs.",
				Priority: notify.PriorityHigh,
				Tags:     []string{"warning"},
			})
		}
		// What the report says of the drive and the ledger must stay current.
		return rep, errors.Join(append(errs, err, a.checkStorage(ctx), a.exportSafeToDelete(ctx))...)
	}
	a.log.InfoContext(ctx, "ingested", "assets", ingested.Assets, "new", ingested.NewRenditions, "changed", ingested.ChangedRenditions,
		"repaired", ingested.Repaired)
	if listed {
		if err = a.checkPhotosActivity(ctx); err != nil {
			errs = append(errs, err)
		}
	}

	// After kei's: what came through iCloud is not taken in twice. Not below
	// the free-space minimum, like a download.
	if !errors.Is(keiErr, platform.ErrLowSpace) {
		if rep.Phone, err = a.takeIn(ctx); err != nil {
			errs = append(errs, fmt.Errorf("photos from the iPhone: %w", err))
		}
	}

	a.setPhase(PhaseVerifying)
	verified, err := Verify(ctx, a.cfg, a.db, a.log, a.now, a.hub.Changed)
	rep.Verified = verified
	if err != nil {
		errs = append(errs, err)
	}
	a.log.InfoContext(ctx, "verified", "checked", verified.Checked, "passed", verified.Passed, "mismatched", verified.Mismatched, "errored", verified.Errored)
	if verified.Mismatched > 0 {
		a.alerts.Event(ctx, notify.Msg{
			Title:    "homecloud: files failed verification",
			Body:     fmt.Sprintf("%d file(s) did not match their download checksum or structure and were quarantined. Nothing will be deleted for those assets.", verified.Mismatched),
			Priority: notify.PriorityUrgent,
			Tags:     []string{"rotating_light"},
		})
	}
	if verified.Errored > 0 {
		a.alerts.Lasting(ctx, alertVerifyUnread, notify.Msg{
			Title:    "homecloud: files could not be checked",
			Body:     fmt.Sprintf("%d downloaded file(s) could not be read back from the archive drive to check them. It is tried again at every sync. If it goes on, check the drive's health.", verified.Errored),
			Priority: notify.PriorityHigh,
			Tags:     []string{"warning"},
		})
	}
	if err := a.checkStorage(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := a.hideHiddenFolder(); err != nil {
		errs = append(errs, err)
	}
	if files, err := export.Write(ctx, a.db, a.cfg.Storage.Root); err != nil {
		errs = append(errs, err)
	} else {
		a.log.InfoContext(ctx, "manifest exported", "files", files)
	}
	if err := a.exportSafeToDelete(ctx); err != nil {
		errs = append(errs, err)
	}
	a.preparePreviews(ctx)
	a.updateViewer(ctx, ingested.FilesChanged())
	return rep, errors.Join(errs...)
}

// updateViewer keeps the viewer ([viewer]) in step with the archive. When
// filesChanged, it queues Immich's scan of Photos/, which otherwise runs
// nightly; then it stacks each edit over its original, which Immich cannot
// pair by itself (files the scan adds are stacked next cycle). Photos/Hidden
// is out of the viewer's sight, so its pairs are left out. The viewer is
// derived, like previews: a failure is logged and retried next cycle, never
// failing the cycle.
func (a *Agent) updateViewer(ctx context.Context, filesChanged bool) {
	if a.cfg.Viewer == (config.Viewer{}) {
		return
	}
	a.setPhase(PhaseUpdatingViewer)
	path, err := a.viewerKey()
	if err != nil {
		a.log.ErrorContext(ctx, "viewer not updated: its API key cannot be located", "err", err)
		return
	}
	key, err := viewer.LoadKey(path)
	if errors.Is(err, viewer.ErrNoKey) {
		a.log.WarnContext(ctx, `viewer not updated: no API key; run "homecloud viewer key --set"`)
		return
	}
	if err != nil {
		a.log.ErrorContext(ctx, "viewer not updated: its API key cannot be read", "err", err)
		return
	}
	pairs, err := a.db.EditPairs(ctx, kei.HiddenPrefix)
	if err != nil {
		a.log.ErrorContext(ctx, "viewer not updated: the edits could not be read", "err", err)
		return
	}
	client := viewer.New(a.cfg.Viewer, key)
	if filesChanged {
		if scanErr := client.ScanPhotos(ctx, a.cfg.Viewer.PhotosPath); scanErr != nil {
			a.log.WarnContext(ctx, "viewer not asked to scan the new files", "err", scanErr)
		}
	}
	res, err := viewer.StackEdits(ctx, client, pairs, a.cfg.Viewer.PhotosPath)
	if err != nil {
		a.log.WarnContext(ctx, "viewer not updated", "err", err, "stacked_now", res.Created)
		return
	}
	// Pairs Immich has not scanned yet are stacked by a later cycle: worth a
	// line only when something changed.
	if res.Created > 0 {
		a.log.InfoContext(ctx, "viewer updated", "stacked_now", res.Created, "stacked", res.Stacked, "not_in_viewer", res.NotInViewer)
	}
}

// checkPhotosActivity judges whether iCloud Photos still receives new items:
// when its newest addition is older than icloud.quiet_after, the phone may
// have stopped uploading (iCloud Photos off, iCloud storage full) and new
// photos may exist only on it. A change is recorded once; the alert repeats
// while it lasts. An empty library has nothing to fall quiet.
func (a *Agent) checkPhotosActivity(ctx context.Context) error {
	newest, err := a.db.NewestAddition(ctx)
	if err != nil || newest == nil {
		return err
	}
	now, quietAfter := a.now(), a.cfg.ICloud.QuietAfter.Std()
	state := ledger.PhotosActive
	if now.Sub(*newest) > quietAfter {
		state = ledger.PhotosQuiet
	}
	previous, changed, err := a.db.RecordPhotosActivity(ctx, state, *newest, quietAfter, now)
	if err != nil {
		return err
	}
	if changed {
		level := slog.LevelInfo
		if state == ledger.PhotosQuiet {
			level = slog.LevelWarn
		}
		a.log.Log(ctx, level, "iCloud Photos activity changed", "from", previous, "to", state, "newest_added_at", *newest)
	}
	if state == ledger.PhotosQuiet {
		days := int(now.Sub(*newest).Hours() / 24)
		a.alerts.Lasting(ctx, alertPhotosQuiet, notify.Msg{
			Title: "homecloud: no new photos in iCloud",
			Body: fmt.Sprintf("Nothing has been added to iCloud Photos for %d days. Photos taken since then may be only on your phone: "+
				"check that iCloud Photos is on and that iCloud storage is not full.", days),
			Priority: notify.PriorityHigh,
			Tags:     []string{"warning"},
		})
	}
	return nil
}

// exportSafeToDelete rewrites the safe-to-delete report at the archive root,
// judged against the storage check this cycle made.
func (a *Agent) exportSafeToDelete(ctx context.Context) error {
	st, _ := a.hub.Snapshot()
	r, err := BuildSafeToDelete(ctx, a.db, a.cfg, st.Storage, a.now())
	if err != nil {
		return err
	}
	if err := export.WriteSafeToDelete(a.cfg.Storage.Root, r.Items, r.Offsite); err != nil {
		return err
	}
	a.log.InfoContext(ctx, "safe-to-delete report exported", "assets", len(r.Items), "bytes", r.Bytes(),
		"withheld", r.Withheld, "not_verified", r.Counts[policy.NotVerified],
		"awaiting_scrub", r.Counts[policy.AwaitingScrub], "too_recent", r.Counts[policy.TooRecent],
		"awaiting_offsite", r.Counts[policy.AwaitingOffsite])
	return nil
}

func (a *Agent) alertAuth(ctx context.Context) {
	a.log.WarnContext(ctx, "kei needs Apple sign-in (2FA)")
	a.alerts.Lasting(ctx, alertSignIn, notify.Msg{
		Title:    "homecloud: Apple sign-in needed",
		Body:     "New photos are not being downloaded. Run: kei login --config <kei config> and approve the code on your iPhone.",
		Priority: notify.PriorityHigh,
		Tags:     []string{"key"},
	})
}

// checkpoint records whether kei kept its iCloud checkpoint in the sync whose
// stats are s, and for how many syncs in a row, continuing the count of the
// last cycle that recorded one. It alerts when that reaches
// kei.checkpoint_alert_cycles: kei keeps the checkpoint for one sync by
// design, but a kept checkpoint means the next sync lists the library again,
// and one kept sync after sync means kei is stuck (rhoopr/kei#924).
func (a *Agent) checkpoint(ctx context.Context, s kei.Stats) (*Checkpoint, error) {
	cp := &Checkpoint{Blocked: s.SyncTokenBlocked, FullEnumerationReason: s.FullEnumerationReason}
	if !cp.Blocked {
		return cp, nil
	}
	cp.Reason, cp.Source, cp.Explanation, cp.Zone = s.SyncTokenBlockedReason, s.SyncTokenBlockedSource,
		s.SyncTokenBlockedExplanation, s.SyncTokenBlockedZone
	cp.BlockedCycles = 1
	switch last, err := a.db.LastFinishedRunWith(ctx, CycleRunKind, CycleCheckpointField); {
	case errors.Is(err, ledger.ErrNotFound):
	case err != nil:
		return cp, fmt.Errorf("kei checkpoint of the previous cycles: %w", err)
	default:
		previous, err := ParseCycleReport(last.Detail)
		if err != nil {
			return cp, fmt.Errorf("kei checkpoint of cycle %d: %w", last.ID, err)
		}
		cp.BlockedCycles += previous.Checkpoint.BlockedCycles
	}
	a.log.InfoContext(ctx, "kei kept its iCloud checkpoint", "syncs_in_a_row", cp.BlockedCycles,
		"reason", cp.Reason, "blocked_by", cp.Source, "explanation", cp.Explanation)
	if cp.BlockedCycles >= a.cfg.Kei.CheckpointAlertCycles {
		// kei's reason is from its fixed vocabulary: it names nothing in the library.
		a.alerts.Lasting(ctx, alertCheckpoint, notify.Msg{
			Title: "homecloud: photo syncs keep re-listing your library",
			Body: fmt.Sprintf("kei kept its place in iCloud Photos for %d syncs in a row (%s), so every sync lists the whole library again. "+
				"Nothing is missed; the app shows kei's explanation.", cp.BlockedCycles, cp.Reason),
			Priority: notify.PriorityDefault,
			Tags:     []string{"warning"},
		})
	}
	return cp, nil
}

// download runs kei unless the archive volume is below its free-space
// minimum, in which case it returns an ErrLowSpace-wrapping error. The report
// is what kei wrote for this sync, nil when it wrote none or it could not be
// read (logged).
func (a *Agent) download(ctx context.Context) (kei.Outcome, *kei.Report, error) {
	if _, err := a.checkSpace(); err != nil {
		return 0, nil, err
	}
	started := a.now()
	outcome, err := kei.Sync(ctx, a.cfg.Kei, a.keiLog)
	if ctx.Err() != nil { // a sync cut short by a stop is the run's to report
		return outcome, nil, err
	}
	return outcome, a.logKeiSync(ctx, outcome, err, started), err
}

// logKeiSync logs what a kei sync that started at started did, from the
// report kei wrote for it, and returns that report (nil if there is none): one
// line, at warning level or above when something needs a look.
func (a *Agent) logKeiSync(ctx context.Context, outcome kei.Outcome, syncErr error, started time.Time) *kei.Report {
	level, attrs := slog.LevelInfo, []any{"outcome", outcome.String()}
	switch {
	case syncErr != nil:
		level, attrs = slog.LevelError, []any{"outcome", KeiOutcomeError, "err", syncErr}
	case outcome != kei.OutcomeOK:
		level = slog.LevelWarn
	}
	rep, err := kei.ReadReport(kei.ReportPath(a.cfg.Kei), started)
	switch {
	case errors.Is(err, kei.ErrNoReport):
		attrs = append(attrs, "report", "none")
	case err != nil:
		level, attrs = max(level, slog.LevelWarn), append(attrs, "report_err", err)
	default:
		s := rep.Stats
		attrs = append(attrs, "status", rep.Status, "seen", s.Seen, "downloaded", s.Downloaded, "failed", s.Failed,
			"bytes", s.BytesDownloaded, "duration_ms", int64(s.ElapsedSeconds*1000),
			"enumeration_errors", s.EnumerationErrors, "enumeration_incomplete", s.EnumerationIncomplete,
			"inventory_drop_assets", s.InventoryDropAssets, "rate_limited", s.RateLimited,
			"state_write_failures", s.StateWriteFailures, "sync_token_blocked", s.SyncTokenBlocked)
		if s.FullEnumerationReason != "" {
			attrs = append(attrs, "full_enumeration_reason", s.FullEnumerationReason)
		}
		if len(rep.Failed) > 0 {
			attrs = append(attrs, "failed_assets", rep.Failed)
		}
		if rep.FailedOmitted > 0 {
			attrs = append(attrs, "failed_assets_omitted", rep.FailedOmitted)
		}
		if rep.Troubled() {
			level = max(level, slog.LevelWarn)
		}
	}
	a.log.Log(ctx, level, "kei sync finished", attrs...)
	if err != nil {
		return nil
	}
	return &rep
}

// ParseCycleReport decodes the detail recorded for a finished cycle run.
func ParseCycleReport(detail string) (CycleReport, error) {
	var rep CycleReport
	if err := json.Unmarshal([]byte(detail), &rep); err != nil {
		return CycleReport{}, fmt.Errorf("decode cycle report: %w", err)
	}
	return rep, nil
}

// checkStorage reads and judges the drives and arrays holding the archive,
// publishes the result, records its changes, and alerts while it is not OK.
// The archive is the only copy of the library at home, so a drive that
// predicts its own failure, or an array that lost its redundancy, is urgent.
func (a *Agent) checkStorage(ctx context.Context) error {
	report := health.Check(ctx, a.readStorage, a.readDrive, a.now())
	a.hub.SetStorage(report)

	previous, changed, err := a.db.RecordDriveHealth(ctx, string(report.State), report.Reasons, report.CheckedAt)
	if err != nil {
		return err
	}
	if changed {
		level := map[health.State]slog.Level{
			health.StateOK:          slog.LevelInfo,
			health.StateUnavailable: slog.LevelWarn,
			health.StateWarning:     slog.LevelWarn,
			health.StateFailing:     slog.LevelError,
		}[report.State]
		a.log.Log(ctx, level, "archive storage health changed", "from", previous, "to", report.State, "reasons", report.Reasons)
		// Better, worse or over: what was last told of has ended.
		a.alerts.Ended(ctx, alertStorage)
	}
	switch report.State {
	case health.StateOK:
	case health.StateWarning, health.StateFailing:
		a.alerts.Lasting(ctx, alertStorage, notify.Msg{
			Title: "homecloud: archive storage needs attention",
			Body: "The storage holding your archive reports a problem" + storageProblems(report) +
				". Replace a failing drive soon, and keep iCloud cleanup off until then. The app shows which and why.",
			Priority: notify.PriorityUrgent,
			Tags:     []string{"rotating_light"},
		})
	case health.StateUnavailable:
		a.alerts.Lasting(ctx, alertStorage, notify.Msg{
			Title:    "homecloud: drive health can't be read",
			Body:     "The health of the drives holding your archive can't be read, so a failing drive would go unnoticed. The safe-to-delete list stays empty until it can. The app shows why.",
			Priority: notify.PriorityHigh,
			Tags:     []string{"warning"},
		})
	}
	return nil
}

// storageProblems counts the drives and arrays with a problem, for an alert:
// ntfy topics are public, so the alert never names a drive (its model, serial
// number or device path) or quotes a reason. The app and the log do.
func storageProblems(r health.Report) string {
	var parts []string
	add := func(n int, what, verdict string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s %s", n, what, verdict))
		}
	}
	count := func(states []health.State, want health.State) int {
		n := 0
		for _, s := range states {
			if s == want {
				n++
			}
		}
		return n
	}
	drives := make([]health.State, 0, len(r.Drives))
	for _, d := range r.Drives {
		drives = append(drives, d.State)
	}
	arrays := make([]health.State, 0, len(r.Arrays))
	for _, a := range r.Arrays {
		arrays = append(arrays, a.State)
	}
	add(count(drives, health.StateFailing), "drive(s)", "failing")
	add(count(arrays, health.StateFailing), "RAID array(s)", "failing")
	add(count(drives, health.StateWarning), "drive(s)", "with a warning")
	add(count(arrays, health.StateWarning), "RAID array(s)", "with a warning")
	if len(parts) == 0 {
		return ""
	}
	return ": " + strings.Join(parts, ", ")
}

// hideHiddenFolder keeps the folder holding iCloud's Hidden photos hidden on
// disk as well, once kei has created it.
func (a *Agent) hideHiddenFolder() error {
	if !*a.cfg.ICloud.IncludeHidden {
		return nil
	}
	dir := kei.HiddenPath(a.cfg.Storage.Root)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("hidden photos folder: %w", err)
	}
	if err := platform.MarkHidden(dir); err != nil {
		return fmt.Errorf("hidden photos folder: %w", err)
	}
	return nil
}

// previewPage is how many assets preparePreviews reads from the ledger at once.
const previewPage = 200

// ThumbnailDir is where rendered thumbnails and previews are cached: derived
// data inside the archive root, hidden like the other dot-folders.
func ThumbnailDir(cfg *config.Config) string {
	return filepath.Join(cfg.Storage.Root, ".cache", "thumbnails")
}

// preparePreviews renders the grid thumbnail of every asset that lacks one,
// so the library browser opens fast. Thumbnails are derived data: failures are
// logged and retried next cycle, never failing the cycle.
func (a *Agent) preparePreviews(ctx context.Context) {
	a.setPhase(PhasePreparingPreviews)
	rendered, failed := 0, 0
	for _, hidden := range []bool{false, true} {
		var after *ledger.LibraryCursor
		for {
			page, err := a.db.LibraryPage(ctx, ledger.LibraryQuery{LibraryFilter: ledger.LibraryFilter{HiddenDir: kei.HiddenPrefix, Hidden: hidden}, After: after, Limit: previewPage})
			if err != nil {
				a.log.ErrorContext(ctx, "previews not prepared: the library could not be read", "err", err)
				return
			}
			for _, asset := range page {
				if asset.Display == nil {
					continue // nothing displayable on disk yet
				}
				cached := a.renderer.CachePath(asset.Display.SHA256, thumbs.Thumb)
				if _, statErr := os.Stat(cached); statErr == nil {
					continue
				}
				// The renderer logs a failure, once until the file renders.
				if _, err := a.renderer.Ensure(ctx, thumbs.Source{Path: asset.Display.LocalPath.In(a.cfg.Storage.Root), SHA256: asset.Display.SHA256}, thumbs.Thumb); err != nil {
					if ctx.Err() != nil {
						return
					}
					failed++
					continue
				}
				rendered++
			}
			if len(page) < previewPage {
				break
			}
			after = &page[len(page)-1].Cursor
		}
	}
	if err := platform.MarkHidden(filepath.Dir(ThumbnailDir(a.cfg))); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.log.WarnContext(ctx, "preview cache folder not hidden", "err", err)
	}
	// Files that keep failing are retried every pass: worth a line only when
	// something new was rendered.
	if rendered > 0 {
		a.log.InfoContext(ctx, "previews prepared", "rendered", rendered, "failed", failed)
	}
}
