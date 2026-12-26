package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/vasilistotskas/homecloud/internal/kei"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/platform"
)

// DamagedDir is the archive folder (under storage.root) that keeps the files
// of repaired renditions, under the UTC time the repair was requested and
// their path inside the Photos folder, or their whole path when the iPhone
// sent them. homecloud never deletes them.
const DamagedDir = "Damaged"

// prepareRepairs readies requested repairs for this cycle's download: it moves
// each failing file aside, has kei mark the missing files for download, and
// abandons the repairs kei will not download again. Completed repairs are
// recorded by Ingest.
func (a *Agent) prepareRepairs(ctx context.Context) error {
	repairs, err := a.db.Repairs(ctx)
	if err != nil || len(repairs) == 0 {
		return err
	}
	root, err := os.OpenRoot(a.cfg.Storage.Root)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer root.Close() //nolint:errcheck // nothing written through the handle is pending

	var errs []error
	refusePhone, err := a.phoneRepairs(ctx)
	if err != nil {
		return err
	}
	var setAside, fromPhone []ledger.RepairRendition
	for _, p := range repairs {
		if p.Library == ledger.PhoneLibrary && refusePhone(p) != "" {
			fromPhone = append(fromPhone, p) // it stays where it is
			continue
		}
		if p.SetAsideAt == nil {
			keptAs, moveErr := a.setAside(root, p)
			if moveErr == nil {
				now := a.now()
				moveErr = a.db.RecordSetAside(ctx, p.Key, keptAs, now)
				p.SetAsideAt, p.KeptAs = &now, keptAs
			}
			if moveErr != nil {
				errs = append(errs, fmt.Errorf("set aside %s/%s/%s: %w", p.Library, p.AssetID, p.Version, moveErr))
				continue
			}
			a.log.InfoContext(ctx, "file set aside for repair", "library", p.Library, "asset", p.AssetID,
				"version", p.Version, "kept_as", keptAs)
		}
		if p.Library == ledger.PhoneLibrary {
			fromPhone = append(fromPhone, p)
		} else {
			setAside = append(setAside, p)
		}
	}
	errs = append(errs, a.abandonRefused(ctx, root, fromPhone, refusePhone))
	if len(setAside) == 0 {
		return errors.Join(errs...)
	}

	if err = kei.Reconcile(ctx, a.cfg.Kei, a.keiLog); err != nil {
		return errors.Join(append(errs, err)...)
	}
	rows, err := kei.Manifest(ctx, a.cfg.Kei, kei.DownloadDir(a.cfg.Storage.Root))
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	return errors.Join(append(errs, a.abandonRefused(ctx, root, setAside, keiRefusal(rows)))...)
}

// phoneRepairs returns the refusal of the repairs of the iPhone's photos,
// which this cycle's takeIn copies again from the inbox.
func (a *Agent) phoneRepairs(ctx context.Context) (func(ledger.RepairRendition) string, error) {
	files, err := a.db.InboxFiles(ctx)
	if err != nil {
		return nil, err
	}
	digests := make(map[string]bool, len(files))
	for _, f := range files {
		digests[f.SHA256] = true
	}
	return func(p ledger.RepairRendition) string { return phoneRepairRefusal(a.cfg.IPhonePhotos, digests, p) }, nil
}

// abandonRefused abandons the repair of every asset with a rendition that
// will not come again, as refusal says, after putting its files back.
func (a *Agent) abandonRefused(ctx context.Context, root *os.Root, repairs []ledger.RepairRendition,
	refusal func(ledger.RepairRendition) string,
) error {
	type asset struct{ library, id string }
	refused := map[asset]string{}
	for _, p := range repairs {
		if reason := refusal(p); reason != "" {
			refused[asset{p.Library, p.AssetID}] = reason
		}
	}

	var errs []error
	for _, p := range repairs {
		if _, ok := refused[asset{p.Library, p.AssetID}]; ok && p.KeptAs != "" {
			if err := a.restore(root, p); err != nil {
				errs = append(errs, err)
				delete(refused, asset{p.Library, p.AssetID}) // tried again next cycle
			}
		}
	}
	for as, reason := range refused {
		if err := a.db.AbandonRepair(ctx, as.library, as.id, reason, a.now()); err != nil {
			errs = append(errs, err)
			continue
		}
		a.log.WarnContext(ctx, "repair abandoned", "library", as.library, "asset", as.id, "reason", reason)
		a.alerts.Event(ctx, notify.Msg{
			Title:    "homecloud: repair not possible",
			Body:     "A quarantined file cannot be brought back: " + reason + ". The file is where it was and stays quarantined.",
			Priority: notify.PriorityDefault,
			Tags:     []string{"warning"},
		})
	}
	return errors.Join(errs...)
}

// keiRefusal is the refusal of kei's renditions, from its manifest after a
// reconcile, which marks every file missing from its recorded path for
// download.
func keiRefusal(rows []kei.ManifestRow) func(ledger.RepairRendition) string {
	byKey := make(map[ledger.Key]kei.ManifestRow, len(rows))
	for _, r := range rows {
		byKey[ledger.Key{Library: r.Library, AssetID: r.AssetID, Version: r.Version}] = r
	}
	return func(p ledger.RepairRendition) string { return keiRefuses(byKey, p) }
}

// keiRefuses says why kei will not download p again, or "" when it will (or
// already did).
func keiRefuses(rows map[ledger.Key]kei.ManifestRow, p ledger.RepairRendition) string {
	r, ok := rows[p.Key]
	switch {
	case !ok:
		return "kei no longer lists the file"
	case r.Status == kei.StatusPolicyExcluded:
		return "kei's settings exclude the file"
	case r.Status == kei.StatusDownloaded && !ledger.DownloadedSince(r.DownloadedAt, *p.SetAsideAt):
		// kei reconcile leaves the records of the files it keeps as history
		// (its protected legacy records) unchanged.
		return "kei keeps its record of the file as downloaded"
	}
	return ""
}

// setAside moves the file of p out of the Photos folder, to DamagedDir under
// the time the repair was requested, and returns where it went (relative to
// storage.root, '/'), or "" when no file is at the recorded path. A file
// already moved by an earlier attempt that stopped before recording it is
// found there.
func (a *Agent) setAside(root *os.Root, p ledger.RepairRendition) (string, error) {
	src := p.LocalPath.OS()
	kept, fromKei := strings.CutPrefix(string(p.LocalPath), kei.PhotosDir+"/")
	if !filepath.IsLocal(src) || !fromKei && !strings.HasPrefix(kept, PhonePhotosDir+"/") {
		return "", fmt.Errorf("%s is in neither of the archive's photo folders", p.LocalPath)
	}
	dest := filepath.Join(DamagedDir, p.RequestedAt.UTC().Format(platform.FileTimeLayout), filepath.FromSlash(kept))
	keptAs := filepath.ToSlash(dest)

	srcInfo, srcErr := root.Lstat(src)
	_, destErr := root.Lstat(dest)
	switch {
	case srcErr == nil && !srcInfo.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a file (%s); it is left in place", p.LocalPath, srcInfo.Mode().Type())
	case srcErr == nil && destErr == nil:
		return "", fmt.Errorf("both %s and %s exist; look into it", p.LocalPath, keptAs)
	case srcErr == nil && errors.Is(destErr, fs.ErrNotExist):
		if err := root.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return "", fmt.Errorf("create %s: %w", path.Dir(keptAs), err)
		}
		if err := root.Rename(src, dest); err != nil {
			return "", fmt.Errorf("move %s aside: %w", p.LocalPath, err)
		}
		return keptAs, nil
	case srcErr == nil:
		return "", fmt.Errorf("check %s: %w", keptAs, destErr)
	case !errors.Is(srcErr, fs.ErrNotExist):
		return "", fmt.Errorf("check %s: %w", p.LocalPath, srcErr)
	case destErr == nil:
		return keptAs, nil
	case errors.Is(destErr, fs.ErrNotExist):
		return "", nil
	default:
		return "", fmt.Errorf("check %s: %w", keptAs, destErr)
	}
}

// restore moves the set-aside file of p back to its recorded path and removes
// the folders it leaves empty, DamagedDir included. A file already moved back
// by an earlier attempt, which stopped before the repair was closed, is found
// there. When both exist, neither is touched.
func (a *Agent) restore(root *os.Root, p ledger.RepairRendition) error {
	dest := p.LocalPath.OS()
	kept := filepath.FromSlash(p.KeptAs)
	destInfo, destErr := root.Lstat(dest)
	_, keptErr := root.Lstat(kept)
	switch {
	case destErr == nil && keptErr == nil:
		return fmt.Errorf("put back %s: a file is at %s again; both are kept", p.KeptAs, p.LocalPath)
	case destErr == nil && errors.Is(keptErr, fs.ErrNotExist) && destInfo.Mode().IsRegular():
		// Put back already.
	case errors.Is(destErr, fs.ErrNotExist):
		if err := root.Rename(kept, dest); err != nil {
			return fmt.Errorf("put back %s: %w", p.KeptAs, err)
		}
	default:
		return fmt.Errorf("put back %s to %s: %w", p.KeptAs, p.LocalPath, errors.Join(destErr, keptErr))
	}
	removeEmptyFolders(root, filepath.Dir(kept))
	return nil
}

// removeEmptyFolders removes dir and then each parent below the archive root
// while they are empty. The first one that is not, or cannot be removed, ends
// it: an empty folder left behind does no harm.
func removeEmptyFolders(root *os.Root, dir string) {
	for ; dir != "."; dir = filepath.Dir(dir) {
		if root.Remove(dir) != nil {
			return
		}
	}
}
