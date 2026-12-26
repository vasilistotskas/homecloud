// Package inbox reads the folder an app on the iPhone delivers its photos to,
// and finds which files belong to one photo. It knows the names Synctrain
// 2.8 gives them (Sushitrain/PhotoBackup.swift), in every folder structure
// the app offers:
//
//	IMG_1.HEIC                         a photo, as it was taken
//	IMG_E1.HEIC, or NAME_edited.HEIC   its edited version
//	IMG_1.AAE                          Apple's record of the edit
//	[Live/]IMG_1.MOV or IMG_1.HEIC.MOV the video of a Live Photo
//	[Video/]IMG_2.MOV                  a video
//
// Each file's modification time is when the photo was taken. The package
// only reads the folder.
package inbox

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/ledger"
)

// Media types, as the ledger records them.
const (
	mediaPhoto     = "photo"
	mediaVideo     = "video"
	mediaLiveImage = "live_photo_image"
	mediaLiveVideo = "live_photo_video"
)

// LiveDir is the folder that holds the videos of Live Photos, in the folder
// structures that sort by type.
const LiveDir = "Live"

// EditedSuffix ends the name of the edited version of NAME: NAME_edited.HEIC.
const EditedSuffix = "_edited"

// sidecarExt is Apple's record of an edit. The edited picture is a file of
// its own, so the record is not taken in; it only tells that one belongs to it.
const sidecarExt = ".aae"

var (
	imageExts = map[string]bool{
		".heic": true, ".heif": true, ".jpg": true, ".jpeg": true, ".png": true, ".dng": true,
		".gif": true, ".webp": true, ".tif": true, ".tiff": true, ".avif": true,
	}
	videoExts = map[string]bool{".mov": true, ".mp4": true, ".m4v": true}
)

// IsImage reports whether name is one of a photo.
func IsImage(name string) bool { return imageExts[strings.ToLower(path.Ext(name))] }

// IsVideo reports whether name is one of a video.
func IsVideo(name string) bool { return videoExts[strings.ToLower(path.Ext(name))] }

// File is one file of a photo or video.
type File struct {
	// Path is relative to the folder, '/'-separated.
	Path string
	// Version and MediaType are the rendition's, as in the ledger.
	Version, MediaType string
	Size               int64
	ModTime            time.Time
}

// Item is one photo or video with everything that belongs to it.
type Item struct {
	// Original is the photo or video as it was taken.
	Original File
	// Edited is its edited version, nil without one.
	Edited *File
	// Live is the video of a Live Photo, nil when it is none or it has not
	// arrived.
	Live *File
}

// Files are the item's files, the original first.
func (i Item) Files() []File {
	out := []File{i.Original}
	for _, f := range []*File{i.Edited, i.Live} {
		if f != nil {
			out = append(out, *f)
		}
	}
	return out
}

// Listing is what the folder holds.
type Listing struct {
	// Items are ordered by the path of their original.
	Items []Item
	// Waiting are edits and Live Photo videos whose photo is not there (yet).
	Waiting []string
	// Unknown are files of a kind homecloud does not know.
	Unknown []string
}

// entry is a photo or video file by the parts of its name.
type entry struct {
	File
	// folder is the one its photo is in, stem the name without the extension.
	folder, stem string
	live         bool
}

// Scan lists the folder fsys.
func Scan(fsys fs.FS) (Listing, error) {
	var l Listing
	var images, videos []entry
	sidecars := map[string]bool{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if private(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(path.Ext(p))
		e := entry{File: File{Path: p}, folder: path.Dir(p), stem: strings.TrimSuffix(d.Name(), path.Ext(p))}
		switch {
		case !d.Type().IsRegular():
			l.Unknown = append(l.Unknown, p)
			return nil
		case ext == sidecarExt:
			sidecars[key(e.folder, e.stem)] = true
			return nil
		case !IsImage(p) && !IsVideo(p):
			l.Unknown = append(l.Unknown, p)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err //nolint:wrapcheck // names the file; wrapped below
		}
		e.Size, e.ModTime = info.Size(), info.ModTime()
		if IsImage(p) {
			images = append(images, e)
			return nil
		}
		if path.Base(e.folder) == LiveDir {
			e.folder, e.live = path.Dir(e.folder), true
		}
		videos = append(videos, e)
		return nil
	})
	if err != nil {
		return Listing{}, fmt.Errorf("list the phone's folder: %w", err)
	}
	l.group(images, videos, sidecars)
	return l, nil
}

// private reports names that are no photos of the owner's: hidden files and
// folders, Syncthing's own (.stfolder, .stversions) and its transfers in
// progress (.syncthing.NAME.tmp, on Windows ~syncthing~NAME.tmp).
func private(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~syncthing~")
}

// key names a photo in a folder; names are compared ignoring case.
func key(folder, name string) string { return folder + "/" + strings.ToLower(name) }

// group finds the edit and the Live Photo video of each photo.
func (l *Listing) group(images, videos []entry, sidecars map[string]bool) {
	byStem := map[string][]int{}
	for i, e := range images {
		byStem[key(e.folder, e.stem)] = append(byStem[key(e.folder, e.stem)], i)
	}
	// An edit is one only next to its photo, or next to the record of the
	// edit: the app writes that first and the photo last.
	items := map[int]*Item{}
	edits := map[int]int{}
	for i, e := range images {
		stem, ok := editOf(e.stem)
		if !ok {
			continue
		}
		switch of := byStem[key(e.folder, stem)]; {
		case len(of) > 0:
			edits[i] = of[0]
		case sidecars[key(e.folder, stem)]:
			edits[i] = -1
		}
	}
	for i, e := range images {
		if _, ok := edits[i]; !ok {
			items[i] = &Item{Original: e.as(ledger.VersionOriginal, mediaPhoto)}
		}
	}
	for i, of := range edits {
		if it := items[of]; it != nil && it.Edited == nil {
			f := images[i].as(ledger.VersionAdjusted, mediaPhoto)
			it.Edited = &f
			continue
		}
		l.Waiting = append(l.Waiting, images[i].Path)
	}
	// "IMG_1.HEIC.MOV" names its photo in full; "IMG_1.MOV" does by its stem.
	byName := map[string]int{}
	for i, e := range images {
		byName[key(e.folder, path.Base(e.Path))] = i
	}
	for _, v := range videos {
		i, ok := byName[key(v.folder, v.stem)]
		if !ok {
			if of := byStem[key(v.folder, v.stem)]; len(of) == 1 {
				i, ok = of[0], true
			}
		}
		it := items[i]
		switch {
		case ok && it != nil && it.Live == nil:
			f := v.as(ledger.VersionLiveOriginal, mediaLiveVideo)
			it.Live = &f
		case ok && it != nil:
			// The same video under the app's other naming.
		case v.live:
			l.Waiting = append(l.Waiting, v.Path)
		default:
			l.Items = append(l.Items, Item{Original: v.as(ledger.VersionOriginal, mediaVideo)})
		}
	}
	for _, it := range items {
		if it.Live != nil {
			it.Original.MediaType = mediaLiveImage
			if it.Edited != nil {
				it.Edited.MediaType = mediaLiveImage
			}
		}
		l.Items = append(l.Items, *it)
	}
	slices.SortFunc(l.Items, func(a, b Item) int { return cmp.Compare(a.Original.Path, b.Original.Path) })
	slices.Sort(l.Waiting)
}

func (e entry) as(version, mediaType string) File {
	f := e.File
	f.Version, f.MediaType = version, mediaType
	return f
}

// editOf is the stem of the photo an edit's stem names: IMG_1 for IMG_E1,
// NAME for NAME_edited.
func editOf(stem string) (string, bool) {
	if n, ok := strings.CutPrefix(stem, "IMG_E"); ok && n != "" {
		return "IMG_" + n, true
	}
	if n, ok := strings.CutSuffix(stem, EditedSuffix); ok && n != "" {
		return n, true
	}
	return "", false
}
