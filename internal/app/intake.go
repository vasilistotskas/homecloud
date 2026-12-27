package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/archive"
	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/inbox"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/notify"
	"github.com/vasilistotskas/homecloud/internal/verify"
)

// PhonePhotosDir is the archive folder (under storage.root) of the photos the
// iPhone sent, by the month they were taken. Photos/ belongs to kei.
const PhonePhotosDir = "iPhone photos"

// phonePartialDir holds copies in progress; it is the only place of
// PhonePhotosDir homecloud deletes from.
const phonePartialDir = PhonePhotosDir + "/.partial"

// alertIntake: photos the phone delivered could not be taken in.
const alertIntake = "phone-intake"

// alertPhoneQuiet: nothing arrived for longer than iphone_photos.quiet_after.
const alertPhoneQuiet = "phone-quiet"

// maxIntakeFailures bounds how many failure messages a report keeps.
const maxIntakeFailures = 20

// IntakeStats is what a cycle took in from the folder the phone delivers to.
type IntakeStats struct {
	// Listed counts the photos and videos in the folder.
	Listed int `json:"listed"`
	// TakenIn counts the ones that got files in the archive, with their
	// Files and Bytes.
	TakenIn int   `json:"taken_in"`
	Files   int   `json:"files"`
	Bytes   int64 `json:"bytes"`
	// Waiting counts edits and Live Photo videos whose photo is not there.
	Waiting int `json:"waiting"`
	// Unknown counts files of a kind homecloud does not know.
	Unknown int `json:"unknown"`
	// Failed counts photos and videos that could not be taken in this time.
	Failed   int      `json:"failed"`
	Failures []string `json:"failures,omitempty"`
}

// intake copies what the phone delivered to iphone_photos.inbox into the
// archive and records it, to be verified like every other photo. It only
// reads the inbox: what is deleted there stays in the archive.
type intake struct {
	a     *Agent
	inbox *os.Root
	root  *os.Root
	// digests are the recorded digests of the inbox's files, by path.
	digests map[string]ledger.InboxFile
	// held are the phone's assets by id and version, without the files a
	// repair waits for; archived are the digests of every sound file.
	held     map[string]map[string]ledger.HeldFile
	archived map[string]bool
}

// takeIn takes in what the phone delivered. A photo that fails is tried again
// next cycle and does not hold up the others.
func (a *Agent) takeIn(ctx context.Context) (st IntakeStats, err error) {
	if !a.cfg.IPhonePhotos.Enabled() {
		return st, nil
	}
	defer func() {
		if ctx.Err() == nil && (err != nil || st.Failed+st.Unknown > 0) {
			a.alerts.Lasting(ctx, alertIntake, notify.Msg{
				Title:    "homecloud: photos from your iPhone are not archived",
				Body:     "Some photos your iPhone sent could not be added to the archive. Keep them on the phone. It is tried again at every sync. See logs.",
				Priority: notify.PriorityHigh,
				Tags:     []string{"warning"},
			})
		}
	}()
	in, err := a.openIntake(ctx)
	if err != nil {
		return st, err
	}
	defer func() { err = errors.Join(err, in.close()) }()

	listing, err := inbox.Scan(in.inbox.FS())
	if err != nil {
		return st, err
	}
	st.Listed, st.Waiting, st.Unknown = len(listing.Items), len(listing.Waiting), len(listing.Unknown)
	if st.Unknown > 0 {
		a.log.WarnContext(ctx, "the iPhone sent files of an unknown kind; they are not archived", "files", listing.Unknown)
	}
	if err = in.forgetGone(ctx, listing); err != nil {
		return st, err
	}
	for _, item := range listing.Items {
		files, size, itemErr := in.take(ctx, item)
		if ctx.Err() != nil {
			return st, fmt.Errorf("take in the iPhone's photos: %w", ctx.Err())
		}
		if itemErr != nil {
			a.log.WarnContext(ctx, "photo from the iPhone not archived; tried again next cycle", "file", item.Original.Path, "err", itemErr)
			st.Failed++
			if len(st.Failures) < maxIntakeFailures {
				st.Failures = append(st.Failures, fmt.Sprintf("%s: %v", item.Original.Path, itemErr))
			}
			continue
		}
		if files > 0 {
			st.TakenIn++
			st.Files += files
			st.Bytes += size
		}
	}
	a.log.InfoContext(ctx, "photos from the iPhone taken in", "listed", st.Listed, "taken_in", st.TakenIn, "files", st.Files,
		"bytes", st.Bytes, "waiting", st.Waiting, "unknown", st.Unknown, "failed", st.Failed)
	return st, a.checkPhoneActivity(ctx)
}

// checkPhoneActivity alerts when nothing new arrived for
// iphone_photos.quiet_after: the app may have stopped sending, which nothing
// else would show. It judges only once something has arrived.
func (a *Agent) checkPhoneActivity(ctx context.Context) error {
	newest, err := a.db.NewestArrival(ctx)
	if err != nil || newest == nil {
		return err
	}
	quiet := a.now().Sub(*newest)
	if quiet <= a.cfg.IPhonePhotos.QuietAfter.Std() {
		return nil
	}
	a.alerts.Lasting(ctx, alertPhoneQuiet, notify.Msg{
		Title: "homecloud: no new photos from your iPhone",
		Body: fmt.Sprintf("Nothing has arrived from your iPhone for %d days. Photos taken since then may be only on the phone: "+
			"open the app that sends them and check that it still does.", int(quiet.Hours()/24)),
		Priority: notify.PriorityHigh,
		Tags:     []string{"warning"},
	})
	return nil
}

// openIntake opens both folders, clears what an interrupted cycle left, and
// reads what is archived already.
func (a *Agent) openIntake(ctx context.Context) (_ *intake, err error) {
	in := &intake{a: a, held: map[string]map[string]ledger.HeldFile{}, archived: map[string]bool{}}
	defer func() {
		if err != nil {
			err = errors.Join(err, in.close())
		}
	}()
	if in.inbox, err = os.OpenRoot(a.cfg.IPhonePhotos.Inbox); err != nil {
		return nil, fmt.Errorf("open iphone_photos.inbox: %w", err)
	}
	if in.root, err = os.OpenRoot(a.cfg.Storage.Root); err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	partial := archive.Path(phonePartialDir).OS()
	if err = in.root.RemoveAll(partial); err != nil {
		return nil, fmt.Errorf("clear %s: %w", phonePartialDir, err)
	}
	if err = in.root.MkdirAll(partial, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", phonePartialDir, err)
	}
	if in.digests, err = a.db.InboxFiles(ctx); err != nil {
		return nil, err
	}
	err = a.db.EachHeldFile(ctx, func(h ledger.HeldFile) error {
		if h.Library == ledger.PhoneLibrary {
			in.hold(h)
		}
		// A damaged file is no reason to leave the phone's behind.
		if !h.Failed && !h.SetAside {
			in.archived[h.SHA256] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return in, nil
}

// hold records a file of the phone's assets. One that a repair set aside is
// missing, but its asset is known, so take copies it again.
func (in *intake) hold(h ledger.HeldFile) {
	if in.held[h.AssetID] == nil {
		in.held[h.AssetID] = map[string]ledger.HeldFile{}
	}
	if !h.SetAside {
		in.held[h.AssetID][h.Version] = h
	}
}

func (in *intake) close() error {
	var errs []error
	for _, r := range []*os.Root{in.inbox, in.root} {
		if r != nil {
			errs = append(errs, r.Close())
		}
	}
	return errors.Join(errs...)
}

// forgetGone drops the digests of files that left the inbox.
func (in *intake) forgetGone(ctx context.Context, l inbox.Listing) error {
	there := map[string]bool{}
	for _, item := range l.Items {
		for _, f := range item.Files() {
			there[f.Path] = true
		}
	}
	var gone []string
	for p := range in.digests {
		if !there[p] {
			gone = append(gone, p)
		}
	}
	return in.a.db.ForgetInboxFiles(ctx, gone)
}

// take copies the files of item the archive lacks and records them, and
// returns how many and how big they were.
//
// The asset's id comes from its pictures alone (phoneAssetID), so a photo
// delivered twice is one asset, and a later edit is another: neither replaces
// a file. A video that arrives after its photo joins it. A photo whose
// pictures are all archived with another one is left out: iCloud's asset has
// the original video too, where the phone may hold a reduced one, and of an
// edited photo Google Photos holds the edited version alone.
func (in *intake) take(ctx context.Context, item inbox.Item) (files int, size int64, err error) {
	sums := map[string]string{}
	for _, f := range item.Files() {
		if sums[f.Version], err = in.digest(ctx, f); err != nil {
			return 0, 0, err
		}
	}
	id := phoneAssetID(sums)
	held := in.held[id]
	if held == nil && in.archived[sums[ledger.VersionOriginal]] && (item.Edited == nil || in.archived[sums[ledger.VersionAdjusted]]) {
		return 0, 0, nil
	}
	var missing []inbox.File
	for _, f := range item.Files() {
		if _, ok := held[f.Version]; !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return 0, 0, nil
	}

	now := in.a.now()
	rs := make([]ledger.Rendition, 0, len(missing))
	for _, f := range item.Files() {
		structure, probe := verify.RequiredTiers(f.MediaType, f.Path)
		r := ledger.Rendition{
			Library: ledger.PhoneLibrary, AssetID: id, Version: f.Version, Filename: path.Base(f.Path), Downloaded: true,
			SizeBytes: uint64(f.Size), //nolint:gosec // sizes are never negative
			SHA256:    sums[f.Version], MediaType: f.MediaType, RequiresStructure: structure, RequiresProbe: probe,
			CreatedAt: item.Original.ModTime, SeenAt: now,
		}
		if h, ok := held[f.Version]; ok {
			if h.SHA256 != r.SHA256 {
				continue // another copy of the video; the first one stays
			}
			r.LocalPath = h.LocalPath
		} else {
			r.LocalPath, r.DownloadedAt = phonePath(id, item.Original.ModTime, f), &now
			if err := in.copy(f, r.LocalPath, r.SHA256); err != nil {
				return 0, 0, err
			}
			files++
			size += f.Size
		}
		rs = append(rs, r)
	}
	if _, err := in.a.db.Ingest(ctx, rs, now); err != nil {
		return 0, 0, err
	}
	for _, r := range rs {
		in.hold(ledger.HeldFile{
			Key:       ledger.Key{Library: r.Library, AssetID: r.AssetID, Version: r.Version},
			LocalPath: r.LocalPath, SHA256: r.SHA256,
		})
		in.archived[r.SHA256] = true
	}
	return files, size, nil
}

// phoneAssetID identifies a photo by its bytes: the digest of the original,
// or of both digests when there is an edit.
func phoneAssetID(sums map[string]string) string {
	edited, ok := sums[ledger.VersionAdjusted]
	if !ok {
		return sums[ledger.VersionOriginal]
	}
	sum := sha256.Sum256([]byte(sums[ledger.VersionOriginal] + "\n" + edited))
	return hex.EncodeToString(sum[:])
}

// phonePath is where a file of asset id is kept: by the month it was taken
// (UTC), with the start of the id, as cameras reuse names.
func phonePath(id string, taken time.Time, f inbox.File) archive.Path {
	const idLength = 12
	base := path.Base(f.Path)
	ext := path.Ext(base)
	return archive.Path(path.Join(PhonePhotosDir, taken.UTC().Format("2006/01"),
		strings.TrimSuffix(base, ext)+"-"+id[:idLength]+ext))
}

// digest is f's SHA-256: the recorded one while its size and time are the
// recorded ones, else read from the file.
func (in *intake) digest(ctx context.Context, f inbox.File) (string, error) {
	if d, ok := in.digests[f.Path]; ok && d.SizeBytes == f.Size && d.ModifiedAt.Equal(f.ModTime) {
		return d.SHA256, nil
	}
	sum, err := in.read(f, io.Discard)
	if err != nil {
		return "", err
	}
	d := ledger.InboxFile{Path: f.Path, SizeBytes: f.Size, ModifiedAt: f.ModTime, SHA256: sum}
	if err := in.a.db.RecordInboxFile(ctx, d); err != nil {
		return "", err
	}
	in.digests[f.Path] = d
	return sum, nil
}

// read copies f to w and returns its SHA-256. A file that is not the one
// listed any more is still being written.
func (in *intake) read(f inbox.File, w io.Writer) (string, error) {
	src, err := in.inbox.Open(archive.Path(f.Path).OS())
	if err != nil {
		return "", fmt.Errorf("open %s: %w", f.Path, err)
	}
	defer src.Close() //nolint:errcheck // read-only
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), src)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", f.Path, err)
	}
	info, err := src.Stat()
	if err != nil {
		return "", fmt.Errorf("check %s: %w", f.Path, err)
	}
	if n != f.Size || info.Size() != f.Size || !info.ModTime().Equal(f.ModTime) {
		return "", fmt.Errorf("%s changed while it was read", f.Path)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// copy puts f at dest in the archive, whole or not at all, with the time it
// was taken. A file already there is one an interrupted cycle did not record,
// and is kept if it is the same.
func (in *intake) copy(f inbox.File, dest archive.Path, want string) (err error) {
	partial := archive.Path(path.Join(phonePartialDir, path.Base(string(dest)))).OS()
	out, err := in.root.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create a copy of %s: %w", f.Path, err)
	}
	defer func() {
		if err != nil {
			if rmErr := in.root.Remove(partial); !errors.Is(rmErr, fs.ErrNotExist) {
				err = errors.Join(err, rmErr)
			}
		}
	}()
	got, err := in.read(f, out)
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("copy %s: %w", f.Path, err)
	}
	if got != want {
		return fmt.Errorf("%s changed since it was first read", f.Path)
	}
	if err := in.root.Chtimes(partial, f.ModTime, f.ModTime); err != nil {
		return fmt.Errorf("date the copy of %s: %w", f.Path, err)
	}
	file := dest.OS()
	if _, statErr := in.root.Lstat(file); statErr == nil {
		if err := verify.Content(dest.In(in.a.cfg.Storage.Root), uint64(f.Size), want); err != nil { //nolint:gosec // sizes are never negative
			return fmt.Errorf("another file is at %s: %w", dest, err)
		}
		if err := in.root.Remove(partial); err != nil {
			return fmt.Errorf("remove the second copy of %s: %w", f.Path, err)
		}
		return nil
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("check %s: %w", dest, statErr)
	}
	if err := in.root.MkdirAll(archive.Path(path.Dir(string(dest))).OS(), 0o700); err != nil {
		return fmt.Errorf("create the folder of %s: %w", dest, err)
	}
	if err := in.root.Rename(partial, file); err != nil {
		return fmt.Errorf("place %s: %w", dest, err)
	}
	return nil
}

// phoneRepairRefusal says why the phone's file p cannot be taken in again,
// or "" when the inbox still holds it. digests are those of the inbox's files.
func phoneRepairRefusal(cfg config.IPhonePhotos, digests map[string]bool, p ledger.RepairRendition) string {
	switch {
	case !cfg.Enabled():
		return "no folder for the iPhone's photos is configured"
	case !digests[p.SHA256]:
		return "the iPhone's folder no longer holds the file"
	}
	return ""
}
