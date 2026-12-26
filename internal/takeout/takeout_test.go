package takeout

import (
	"archive/zip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/inbox"
)

const (
	exportID = "takeout-20261226T184700Z"
	year     = "Takeout/Google Photos/Photos from 2026/"
)

var taken = time.Date(2026, 5, 3, 14, 5, 6, 0, time.UTC)

// rec is a record's content for a photo taken at taken plus the hours.
func rec(hours int) string {
	return fmt.Sprintf(`{"title": "x", "photoTakenTime": {"timestamp": "%d", "formatted": "x"}}`,
		taken.Add(time.Duration(hours)*time.Hour).Unix())
}

// export writes one .zip per map of names to contents and returns its folder.
func export(t *testing.T, parts ...map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for i, files := range parts {
		writeZip(t, filepath.Join(dir, fmt.Sprintf("%s-1-%03d.zip", exportID, i+1)), files)
	}
	return dir
}

func writeZip(t *testing.T, name string, files map[string]string) {
	t.Helper()
	out, err := os.Create(name) //nolint:gosec // a name under t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(out)
	for n, content := range files {
		f, err := w.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) *Export {
	t.Helper()
	e, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	return e
}

// What package inbox makes of an unpacked export: the files that belong
// together, their contents and when they were taken.
func TestUnpackIsReadByTheInbox(t *testing.T) {
	dir := export(t, map[string]string{
		"Takeout/archive_browser.html":                                "<html>",
		year + "metadata.json":                                        `{"title": "Photos from 2026"}`,
		year + "IMG_1.HEIC":                                           "live picture",
		year + "IMG_1.HEIC.supplemental-metadata.json":                rec(1),
		year + "IMG_1(1).HEIC":                                        "another picture of the name",
		year + "IMG_1(1)":                                             "its video",
		year + "IMG_2.JPG.supplemental-metadata.json":                 rec(3),
		year + "IMG_2-edited.JPG":                                     "edit",
		year + "IMG_3.HEIC":                                           "picture with the name of a video",
		year + "IMG_3.HEIC.supplemental-metadata.json":                rec(4),
		year + "IMG_3.MOV":                                            "video with the name of a picture",
		year + "Screenshot_20231027_123303_Facebook.jpg":              "long name",
		year + "temp_image_1065C9AB-64E4-477D-A5E1-4573096BB6EB.webp": "longer name",
	}, map[string]string{
		// The other halves are in the second file.
		year + "IMG_1.MP4": "live video",
		year + "IMG_1.HEIC.supplemental-metadata(1).json": rec(2),
		year + "IMG_2.JPG": "before the edit",
		year + "IMG_3.MOV.supplemental-metadata.json":                                            rec(5),
		year + "Screenshot_20231027_123303_Facebook.jpg.supplemental-metadata.json":              rec(6),
		year + "temp_image_1065C9AB-64E4-477D-A5E1-4573096BB6EB.webp.supplemental-metadata.json": rec(7),
	})
	e := open(t, dir)
	if e.ID != exportID || e.Photos != 6 || e.Videos != 1 || e.LiveVideos != 2 || e.Edits != 1 {
		t.Errorf("export = %+v", *e)
	}

	to := t.TempDir()
	got, err := e.Unpack(t.Context(), to)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(to, exportID); got != want {
		t.Errorf("unpacked to %s, want %s", got, want)
	}
	fsys := os.DirFS(to)
	listing, err := inbox.Scan(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Waiting)+len(listing.Unknown) != 0 {
		t.Errorf("waiting %q, unknown %q", listing.Waiting, listing.Unknown)
	}
	var items []string
	var size uint64
	for _, item := range listing.Items {
		var parts []string
		for _, f := range item.Files() {
			content, err := os.ReadFile(filepath.Join(to, filepath.FromSlash(f.Path))) //nolint:gosec // a name under t.TempDir()
			if err != nil {
				t.Fatal(err)
			}
			size += uint64(len(content))
			parts = append(parts, fmt.Sprintf("%s=%s @%s", f.Version, content, f.ModTime.Sub(taken)))
		}
		items = append(items, strings.Join(parts, " + "))
	}
	slices.Sort(items)
	want := []string{
		"original=another picture of the name @2h0m0s + live_original=its video @2h0m0s",
		"original=before the edit @3h0m0s + adjusted=edit @3h0m0s",
		"original=live picture @1h0m0s + live_original=live video @1h0m0s",
		"original=long name @6h0m0s",
		"original=longer name @7h0m0s",
		"original=picture with the name of a video @4h0m0s",
		"original=video with the name of a picture @5h0m0s",
	}
	if !slices.Equal(items, want) {
		t.Errorf("items:\n%s\nwant:\n%s", strings.Join(items, "\n"), strings.Join(want, "\n"))
	}
	if size != e.Bytes {
		t.Errorf("Bytes = %d, unpacked %d", e.Bytes, size)
	}

	if _, err := e.Unpack(t.Context(), to); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a second run: %v, want a refusal", err)
	}
}

func TestOpenRefusesWhatItCannotPlace(t *testing.T) {
	const record = ".supplemental-metadata.json"
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			"a photo without a record",
			map[string]string{year + "IMG_1.HEIC": "a"},
			[]string{year + "IMG_1.HEIC: no record says when it was taken"},
		},
		{
			"a video without a record or a photo",
			map[string]string{year + "IMG_1.MOV": "a"},
			[]string{year + "IMG_1.MOV: no record says when it was taken, and the file it belongs to is not there"},
		},
		{
			"a video of two photos",
			map[string]string{
				year + "IMG_1.HEIC": "a", year + "IMG_1.HEIC" + record: rec(0),
				year + "IMG_1.JPG": "b", year + "IMG_1.JPG" + record: rec(0),
				year + "IMG_1.MOV": "c",
			},
			[]string{year + "IMG_1.MOV: belongs to "},
		},
		{
			"a video numbered unlike its photo",
			map[string]string{
				year + "IMG_1.HEIC": "a", year + "IMG_1.HEIC" + record: rec(0), year + "IMG_1(1).MOV": "b",
			},
			[]string{year + "IMG_1(1).MOV: no record"},
		},
		{
			"an edit without its photo",
			map[string]string{year + "IMG_1-edited.HEIC": "a"},
			[]string{year + "IMG_1-edited.HEIC: no record"},
		},
		{
			"a missing photo",
			map[string]string{year + "IMG_1.HEIC" + record: rec(0)},
			[]string{year + "IMG_1.HEIC" + record + ": describes a file that is not in the export"},
		},
		{
			"no time",
			map[string]string{
				year + "IMG_1.HEIC": "a", year + "IMG_1.HEIC" + record: `{"photoTakenTime": {"timestamp": "0"}}`,
			},
			[]string{
				year + "IMG_1.HEIC" + record + `: no time the photo was taken: "0"`,
				year + "IMG_1.HEIC: no record says when it was taken",
			},
		},
		{
			"a damaged record",
			map[string]string{year + "IMG_1.HEIC" + record: `{"photo`},
			[]string{year + "IMG_1.HEIC" + record + ": not a record"},
		},
		{
			"an unknown kind",
			map[string]string{year + "IMG_1.XYZ": "a"},
			[]string{year + "IMG_1.XYZ: a file of an unknown kind"},
		},
		{
			"no extension",
			map[string]string{year + "IMG_1": "a", year + "IMG_1" + record: rec(0)},
			[]string{year + "IMG_1: no extension says"},
		},
		{
			"a name that leads out",
			map[string]string{"../IMG_1.HEIC": "a"},
			[]string{"../IMG_1.HEIC: not a name a file can have here"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Open(export(t, tt.files))
			p, ok := errors.AsType[*ProblemError](err)
			if !ok {
				t.Fatalf("Open = %v, want a ProblemError", err)
			}
			if len(p.Problems) != len(tt.want) {
				t.Fatalf("problems = %q, want %q", p.Problems, tt.want)
			}
			for i, want := range tt.want {
				if !strings.HasPrefix(p.Problems[i], want) {
					t.Errorf("problem %q, want %q", p.Problems[i], want)
				}
			}
		})
	}
}

func TestOpenRefusesTheSameFileTwice(t *testing.T) {
	photo := map[string]string{year + "IMG_1.HEIC": "a", year + "IMG_1.HEIC.supplemental-metadata.json": rec(0)}
	_, err := Open(export(t, photo, map[string]string{year + "img_1.heic": "b"}))
	if p, ok := errors.AsType[*ProblemError](err); !ok || len(p.Problems) != 1 || !strings.Contains(p.Problems[0], "twice") {
		t.Errorf("Open = %v", err)
	}
}

func TestOpenRefusesTheWrongFolder(t *testing.T) {
	if _, err := Open(t.TempDir()); err == nil || !strings.Contains(err.Error(), "holds no takeout") {
		t.Errorf("an empty folder: %v", err)
	}
	dir := export(t, map[string]string{})
	writeZip(t, filepath.Join(dir, "takeout-20270101T000000Z-1-001.zip"), nil)
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "more than one export") {
		t.Errorf("two exports: %v", err)
	}
}

// A damaged .zip file leaves nothing behind that could be taken in.
func TestUnpackIsWholeOrNotAtAll(t *testing.T) {
	const content = "the bytes of the second photo"
	dir := export(t, map[string]string{
		year + "IMG_1.HEIC": "a", year + "IMG_1.HEIC.supplemental-metadata.json": rec(0),
	})
	second := filepath.Join(dir, exportID+"-1-002.zip")
	out, err := os.Create(second) //nolint:gosec // a name under t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(out)
	for name, c := range map[string]string{year + "IMG_2.HEIC": content, year + "IMG_2.HEIC.supplemental-metadata.json": rec(0)} {
		f, createErr := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if createErr != nil {
			t.Fatal(createErr)
		}
		if _, err = f.Write([]byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	if err = errors.Join(w.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(second) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	damaged := strings.Replace(string(data), content, strings.ToUpper(content), 1)
	if err = os.WriteFile(second, []byte(damaged), 0o600); err != nil { //nolint:gosec // the test's own file
		t.Fatal(err)
	}

	to := t.TempDir()
	if _, err = open(t, dir).Unpack(t.Context(), to); !errors.Is(err, zip.ErrChecksum) {
		t.Errorf("Unpack = %v, want a checksum error", err)
	}
	left, err := os.ReadDir(to)
	if err != nil || len(left) != 0 {
		t.Errorf("left behind %v, %v", left, err)
	}
}
