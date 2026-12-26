// Package takeout reads a Google Photos export, the .zip files Google Takeout
// makes, and writes its photos and videos into a folder package inbox reads.
//
// Google names the files of one photo like this:
//
//	IMG_1.HEIC                                the photo or video
//	IMG_1.HEIC.supplemental-metadata.json     its record, with the time it was taken
//	IMG_1.MP4                                 the video of a Live Photo, without a record
//	IMG_1-edited.HEIC                         its version edited in Google Photos, without a record
//	IMG_1(1).HEIC                             another photo of the same name
//	IMG_1.HEIC.supplemental-metadata(1).json  and its record
//
// A record's name is cut to 46 characters, without the number and ".json". The
// files of one photo can be in different .zip files.
package takeout

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/vasilistotskas/homecloud/internal/inbox"
	"github.com/vasilistotskas/homecloud/internal/platform"
)

const (
	recordExt    = ".json"
	recordSuffix = ".supplemental-metadata"
	// maxRecordName is how long a record's name is at most, in UTF-16 units,
	// without the number and recordExt.
	maxRecordName = 46
	// maxRecordSize bounds what is read of a record; real ones have 1-2 KB.
	maxRecordSize = 1 << 20
	editedSuffix  = "-edited"
	// indexPage is the page Google adds to every export.
	indexPage = "archive_browser.html"
	// unpackingDir holds the files until all are there. Package inbox skips
	// it, so half an export is never taken in: a photo without its edit would
	// become a photo of its own.
	unpackingDir = ".unpacking"
)

var (
	// partName is the name of an export's .zip file; the group names the export.
	partName = regexp.MustCompile(`^(takeout-\d{8}T\d{6}Z)-.*\.zip$`)
	// numbered splits "NAME(1)" into the name and its number.
	numbered = regexp.MustCompile(`^(.+)\((\d+)\)$`)
)

// ProblemError lists the files of an export that cannot be placed. Nothing
// was written.
type ProblemError struct{ Problems []string }

func (e *ProblemError) Error() string {
	return fmt.Sprintf("%d file(s) of the export cannot be placed, so nothing was unpacked:\n  %s",
		len(e.Problems), strings.Join(e.Problems, "\n  "))
}

// Export is a Google Photos export, ready to unpack.
type Export struct {
	// ID names the export, such as "takeout-20261226T184700Z".
	ID string
	// Photos and Videos count what the export holds; LiveVideos and Edits the
	// files that belong to one of the photos.
	Photos, Videos, LiveVideos, Edits int
	// Bytes is the size of all of them.
	Bytes uint64

	files []file
	zips  []*zip.ReadCloser
}

// file is a photo or video of the export.
type file struct {
	entry *zip.File
	// to is where it goes, '/'-separated.
	to    string
	taken time.Time
}

// Open reads what the .zip files of one export in dir hold. It returns a
// ProblemError when it cannot tell the place or the time of a file, or a file
// the export describes is missing, as when one of the .zip files is.
func Open(dir string) (_ *Export, err error) {
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list the export's folder: %w", err)
	}
	e := &Export{}
	defer func() {
		if err != nil {
			err = errors.Join(err, e.Close())
		}
	}()
	for _, n := range names {
		m := partName.FindStringSubmatch(n.Name())
		if m == nil {
			continue
		}
		if e.ID != "" && e.ID != m[1] {
			return nil, fmt.Errorf("%s holds more than one export (%s and %s): move the others away", dir, e.ID, m[1])
		}
		e.ID = m[1]
		z, openErr := zip.OpenReader(filepath.Join(dir, n.Name()))
		if openErr != nil {
			return nil, fmt.Errorf("open %s: %w", n.Name(), openErr)
		}
		e.zips = append(e.zips, z)
	}
	if e.ID == "" {
		return nil, fmt.Errorf("%s holds no takeout-*.zip file", dir)
	}
	return e, e.plan()
}

// Close closes the .zip files.
func (e *Export) Close() error {
	var errs []error
	for _, z := range e.zips {
		errs = append(errs, z.Close())
	}
	return errors.Join(errs...)
}

// folder is what one folder of the export holds, over all its .zip files.
type folder struct {
	name    string
	media   []media
	records map[recordKey]*record
}

// media is a photo or video by the parts of its name: IMG_1(2).HEIC has the
// stem IMG_1, the number 2 and the extension .HEIC.
type media struct {
	entry             *zip.File
	stem, number, ext string
	image             bool
	taken             time.Time
	hasRecord         bool
}

type recordKey struct{ name, number string }

type record struct {
	path  string
	taken time.Time
	used  bool
}

// plan decides where every file of the export goes.
func (e *Export) plan() error {
	folders := map[string]*folder{}
	seen := map[string]bool{}
	var problems []string
	problem := func(p, why string) { problems = append(problems, p+": "+why) }
	for _, z := range e.zips {
		for _, f := range z.File {
			if strings.HasSuffix(f.Name, "/") {
				continue
			}
			dir, base := path.Split(f.Name)
			at := folders[dir]
			if at == nil {
				at = &folder{name: path.Base(dir), records: map[recordKey]*record{}}
				folders[dir] = at
			}
			isMedia := inbox.IsImage(base) || inbox.IsVideo(base)
			switch lower := strings.ToLower(f.Name); {
			case base == indexPage:
			case !filepath.IsLocal(filepath.FromSlash(f.Name)) || strings.Contains(f.Name, `\`):
				problem(f.Name, "not a name a file can have here")
			case isMedia && seen[lower]:
				problem(f.Name, "twice in the export")
			case isMedia:
				seen[lower] = true
				at.media = append(at.media, parseMedia(f))
			case strings.EqualFold(path.Ext(base), recordExt):
				if err := at.addRecord(f); err != nil {
					problem(f.Name, err.Error())
				}
			default:
				problem(f.Name, "a file of an unknown kind")
			}
		}
	}
	for _, at := range folders {
		at.date()
		for _, m := range at.media {
			to, err := e.place(at, m)
			if err != nil {
				problem(m.entry.Name, err.Error())
				continue
			}
			e.files = append(e.files, to)
			e.Bytes += m.entry.UncompressedSize64
		}
		for _, r := range at.records {
			if !r.used {
				problem(r.path, "describes a file that is not in the export")
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return &ProblemError{Problems: problems}
	}
	slices.SortFunc(e.files, func(a, b file) int { return cmp.Compare(a.to, b.to) })
	return nil
}

func parseMedia(f *zip.File) media {
	base := path.Base(f.Name)
	m := media{entry: f, ext: path.Ext(base), image: inbox.IsImage(base)}
	m.stem, m.number = splitNumber(strings.TrimSuffix(base, m.ext))
	return m
}

// splitNumber splits the number off a name that repeats: "IMG_1(2)".
func splitNumber(name string) (rest, number string) {
	if m := numbered.FindStringSubmatch(name); m != nil {
		return m[1], m[2]
	}
	return name, ""
}

// addRecord reads a .json file. Those that describe no photo (an album, the
// comments on one) have no time a photo was taken, and are left out.
func (at *folder) addRecord(f *zip.File) error {
	r, err := f.Open()
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer r.Close() //nolint:errcheck // read-only
	data, err := io.ReadAll(io.LimitReader(r, maxRecordSize+1))
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	if len(data) > maxRecordSize {
		return errors.New("too big for a record")
	}
	var content struct {
		PhotoTakenTime *struct {
			Timestamp string `json:"timestamp"`
		} `json:"photoTakenTime"`
	}
	if err = json.Unmarshal(data, &content); err != nil {
		return fmt.Errorf("not a record: %w", err)
	}
	if content.PhotoTakenTime == nil {
		return nil
	}
	seconds, err := strconv.ParseInt(content.PhotoTakenTime.Timestamp, 10, 64)
	if err != nil || seconds == 0 {
		return fmt.Errorf("no time the photo was taken: %q", content.PhotoTakenTime.Timestamp)
	}
	base := path.Base(f.Name)
	name, number := splitNumber(strings.TrimSuffix(base, path.Ext(base)))
	key := recordKey{name, number}
	if other := at.records[key]; other != nil {
		return fmt.Errorf("the same record as %s", other.path)
	}
	at.records[key] = &record{path: f.Name, taken: time.Unix(seconds, 0).UTC()}
	return nil
}

// date gives every file that has a record its time.
func (at *folder) date() {
	for i := range at.media {
		m := &at.media[i]
		if r := at.records[recordKey{recordName(m.stem + m.ext), m.number}]; r != nil {
			m.taken, m.hasRecord, r.used = r.taken, true, true
		}
	}
}

// recordName is the name of the record of the file called name, without its
// number and ".json".
func recordName(name string) string {
	units := utf16.Encode([]rune(name + recordSuffix))
	return string(utf16.Decode(units[:min(len(units), maxRecordName)]))
}

// place decides where m goes, by the names package inbox knows. A video with
// a record of its own is no part of a photo, and goes where it is not taken
// for one.
func (e *Export) place(at *folder, m media) (file, error) {
	name := path.Base(m.entry.Name)
	if m.hasRecord {
		if m.image {
			e.Photos++
			return file{m.entry, path.Join(at.name, name), m.taken}, nil
		}
		e.Videos++
		return file{m.entry, path.Join(at.name, "Video", name), m.taken}, nil
	}
	if stem, ok := strings.CutSuffix(m.stem, editedSuffix); ok {
		of, err := at.original(stem, m.number, m.image)
		if err != nil {
			return file{}, err
		}
		e.Edits++
		original := path.Base(of.entry.Name)
		to := path.Join(at.name, strings.TrimSuffix(original, of.ext)+inbox.EditedSuffix+m.ext)
		if !m.image {
			to = path.Join(at.name, "Video", path.Base(to))
		}
		return file{m.entry, to, of.taken}, nil
	}
	if m.image {
		return file{}, errors.New("no record says when it was taken")
	}
	of, err := at.original(m.stem, m.number, true)
	if err != nil {
		return file{}, err
	}
	e.LiveVideos++
	return file{m.entry, path.Join(at.name, inbox.LiveDir, path.Base(of.entry.Name)+m.ext), of.taken}, nil
}

// original is the one photo (or video) with a record that a file without one
// belongs to.
func (at *folder) original(stem, number string, image bool) (media, error) {
	var found []media
	for _, m := range at.media {
		if m.hasRecord && m.image == image && m.number == number && strings.EqualFold(m.stem, stem) {
			found = append(found, m)
		}
	}
	switch len(found) {
	case 0:
		return media{}, errors.New("no record says when it was taken, and the file it belongs to is not there")
	case 1:
		return found[0], nil
	}
	return media{}, fmt.Errorf("belongs to %s or to %s", path.Base(found[0].entry.Name), path.Base(found[1].entry.Name))
}

// Unpack writes the export to a new folder of dir named after it, each file
// dated when it was taken, and returns the folder. It is there whole or not
// at all.
func (e *Export) Unpack(ctx context.Context, dir string) (_ string, err error) {
	space, err := platform.DiskSpace(dir)
	if err != nil {
		return "", err
	}
	if space.Free <= e.Bytes {
		return "", fmt.Errorf("the export needs %d bytes and the drive of %s has %d free", e.Bytes, dir, space.Free)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("open the folder to unpack to: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if _, statErr := root.Lstat(e.ID); statErr == nil {
		return "", fmt.Errorf("%s is unpacked in %s already", e.ID, dir)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("check for %s: %w", e.ID, statErr)
	}
	if err = root.RemoveAll(unpackingDir); err != nil {
		return "", fmt.Errorf("clear what an interrupted run left: %w", err)
	}
	defer func() {
		if rmErr := root.RemoveAll(unpackingDir); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("clear %s: %w", unpackingDir, rmErr))
		}
	}()
	for _, f := range e.files {
		if err = ctx.Err(); err != nil {
			return "", fmt.Errorf("unpack: %w", err)
		}
		if err = f.write(root, path.Join(unpackingDir, f.to)); err != nil {
			return "", err
		}
	}
	if err = root.Rename(unpackingDir, e.ID); err != nil {
		return "", fmt.Errorf("place the unpacked export: %w", err)
	}
	return filepath.Join(dir, e.ID), nil
}

// write puts the file at dest. Its bytes are checked against the export's own
// checksum (package zip does so at the end of a file).
func (f file) write(root *os.Root, dest string) (err error) {
	dest = filepath.FromSlash(dest)
	if err = root.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return fmt.Errorf("create the folder of %s: %w", f.to, err)
	}
	src, err := f.entry.Open()
	if err != nil {
		return fmt.Errorf("open %s: %w", f.entry.Name, err)
	}
	defer src.Close() //nolint:errcheck // read-only
	out, err := root.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", f.to, err)
	}
	_, err = io.Copy(out, src) //nolint:gosec // Unpack checked the size against the free space
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("unpack %s: %w", f.entry.Name, err)
	}
	if err = root.Chtimes(dest, f.taken, f.taken); err != nil {
		return fmt.Errorf("date %s: %w", f.to, err)
	}
	return nil
}
