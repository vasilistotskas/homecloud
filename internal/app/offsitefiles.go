package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/files"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/restic"
)

// OffsiteFilesRunKind is the ledger run kind of an off-site copy of the Files
// folders. It is a run of its own, after the archive's: a folder that cannot
// be read must not fail the run that proves the archive's copy, which the
// safe-to-delete list needs.
const OffsiteFilesRunKind = "offsite_files"

// offsiteFilesTag marks the snapshots of Files folders.
const offsiteFilesTag = "homecloud-files"

// OffsiteFilesReport is recorded as the detail of each off-site copy of the
// Files folders. Its outcome is one of OffsiteReport's.
type OffsiteFilesReport struct {
	Outcome string `json:"outcome"`
	// Folders are those the run got to, in configuration order.
	Folders []OffsiteFolder `json:"folders,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// OffsiteFolder is what a run did with one Files folder.
type OffsiteFolder struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// SnapshotID is the folder's snapshot; empty when none was taken.
	SnapshotID    string `json:"snapshot_id,omitempty"`
	FilesNew      uint64 `json:"files_new"`
	FilesChanged  uint64 `json:"files_changed"`
	BytesUploaded uint64 `json:"bytes_uploaded"`
	TotalFiles    uint64 `json:"total_files"`
	TotalBytes    uint64 `json:"total_bytes"`
	// Error says why the folder's copy is missing or not whole, and
	// ReadErrors are restic's messages about files it could not read.
	Error      string   `json:"error,omitempty"`
	ReadErrors []string `json:"read_errors,omitempty"`
}

// ParseOffsiteFilesReport decodes the detail recorded for a finished off-site
// copy of the Files folders.
func ParseOffsiteFilesReport(detail string) (OffsiteFilesReport, error) {
	var rep OffsiteFilesReport
	if err := json.Unmarshal([]byte(detail), &rep); err != nil {
		return OffsiteFilesReport{}, fmt.Errorf("decode off-site files report: %w", err)
	}
	return rep, nil
}

// copyOffsiteFiles takes a snapshot of every Files folder in the off-site
// repository, one per folder, so restic compares each with its own last one
// whatever happens to the others. The archive's run reads the repository's
// data back, theirs included.
func (a *Agent) copyOffsiteFiles(ctx context.Context) (any, bool) {
	rep := OffsiteFilesReport{Outcome: OffsiteOutcomeError}
	repo, err := a.openOffsite(ctx)
	if err != nil {
		rep.Outcome, rep.Error = offsiteOutcome(err), err.Error()
		a.log.ErrorContext(ctx, "off-site copy of the Files folders not made; tried again next cycle", "outcome", rep.Outcome, "err", err)
		a.alertOffsiteFailed(ctx, rep.Outcome)
		return rep, false
	}
	limit := a.cfg.Offsite.MaxDuration.Std()
	bctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	failed := 0
	for _, l := range a.cfg.Files.Locations {
		folder, err := copyOffsiteFolder(bctx, repo, l)
		if err != nil {
			folder.Error = err.Error()
		}
		rep.Folders = append(rep.Folders, folder)
		switch {
		case err != nil && ctx.Err() != nil:
			rep.Error = err.Error()
			return rep, false
		case err != nil && bctx.Err() != nil:
			rep.Outcome = OffsiteOutcomeIncomplete
			rep.Error = fmt.Sprintf("the upload took longer than offsite.max_duration (%s); restic keeps what it uploaded and the next run continues", limit)
			a.log.InfoContext(ctx, "off-site upload of the Files folders stopped at its time limit; the next run continues it")
			return rep, false
		case err != nil:
			failed++
			a.log.ErrorContext(ctx, "folder of the Files page not copied off-site; tried again next cycle", "location", l.Name, "err", err)
		default:
			a.log.InfoContext(ctx, "folder of the Files page copied off-site", "location", l.Name, "snapshot", folder.SnapshotID,
				"files_new", folder.FilesNew, "files_changed", folder.FilesChanged, "bytes_uploaded", folder.BytesUploaded)
		}
	}
	if failed > 0 {
		rep.Error = fmt.Sprintf("%d of %d folders not copied in full", failed, len(rep.Folders))
		a.alerts.Lasting(ctx, alertOffsiteFiles, notify.Msg{
			Title:    "homecloud: a Files folder is not in the off-site copy",
			Body:     fmt.Sprintf("%d folder(s) of the Files page could not be copied off-site in full; they are tried again next cycle. The app shows why.", failed),
			Priority: notify.PriorityHigh,
			Tags:     []string{"warning"},
		})
		return rep, false
	}
	a.alerts.Ended(ctx, alertOffsiteFiles)
	rep.Outcome = OffsiteOutcomeOK
	return rep, true
}

// copyOffsiteFolder takes one folder's snapshot, without homecloud's own
// folder in it: unfinished uploads and the trash.
func copyOffsiteFolder(ctx context.Context, repo restic.Repo, l config.Location) (OffsiteFolder, error) {
	folder := OffsiteFolder{Name: l.Name, Path: l.Path}
	switch info, err := os.Stat(l.Path); {
	case err != nil:
		return folder, fmt.Errorf("the folder cannot be opened: %w", err)
	case !info.IsDir():
		return folder, fmt.Errorf("%s is not a folder", l.Path)
	}
	res, err := repo.Backup(ctx, offsiteFilesTag, []string{l.Path}, []string{filepath.Join(l.Path, files.Reserved)})
	sum := res.Summary
	folder.SnapshotID, folder.FilesNew, folder.FilesChanged = sum.SnapshotID, sum.FilesNew, sum.FilesChanged
	folder.BytesUploaded, folder.TotalFiles, folder.TotalBytes = sum.DataAddedPacked, sum.TotalFilesProcessed, sum.TotalBytesProcessed
	folder.ReadErrors = res.Errors
	return folder, err //nolint:wrapcheck // restic's own error names the command
}

// OffsiteFoldersAt is, by path, since when each Files folder is in the
// off-site copy: what was in it then is in there. That is the start of the
// last run that copied every folder in full; a folder it did not know, such
// as one configured since, is absent.
func OffsiteFoldersAt(ctx context.Context, db OffsiteRuns) (map[string]time.Time, error) {
	last, err := db.LastOKRun(ctx, OffsiteFilesRunKind)
	switch {
	case errors.Is(err, ledger.ErrNotFound):
		return map[string]time.Time{}, nil
	case err != nil:
		return nil, err
	}
	rep, err := ParseOffsiteFilesReport(last.Detail)
	if err != nil {
		return nil, err
	}
	at := make(map[string]time.Time, len(rep.Folders))
	for _, f := range rep.Folders {
		at[f.Path] = last.StartedAt
	}
	return at, nil
}
