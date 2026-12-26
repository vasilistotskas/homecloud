package inbox

import (
	"slices"
	"testing"
	"testing/fstest"
	"time"
)

var taken = time.Date(2026, 3, 9, 19, 40, 0, 0, time.UTC)

func folder(names ...string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for _, n := range names {
		fsys[n] = &fstest.MapFile{Data: []byte(n), ModTime: taken}
	}
	return fsys
}

// shape is an item as "original+edit+live", each with its media type.
func shape(i Item) string {
	out := ""
	for _, f := range i.Files() {
		if out != "" {
			out += " + "
		}
		out += f.Version + " " + f.MediaType + " " + f.Path
	}
	return out
}

// What Synctrain 2.8 delivered in the trial of 2026-12-26 (#32), and the
// names its other folder structures give.
func TestScan(t *testing.T) {
	tests := []struct {
		name             string
		files            []string
		items            []string
		waiting, unknown []string
	}{
		{
			name:  "a photo",
			files: []string{"2026-12-24/IMG_9500.HEIC"},
			items: []string{"original photo 2026-12-24/IMG_9500.HEIC"},
		},
		{
			name:  "an edited photo",
			files: []string{"2026-02-03/IMG_7602.AAE", "2026-02-03/IMG_7602.HEIC", "2026-02-03/IMG_E7602.heic"},
			items: []string{"original photo 2026-02-03/IMG_7602.HEIC + adjusted photo 2026-02-03/IMG_E7602.heic"},
		},
		{
			name:  "an edited photo that is not named by the camera",
			files: []string{"d/holiday.JPG", "d/holiday_edited.jpg"},
			items: []string{"original photo d/holiday.JPG + adjusted photo d/holiday_edited.jpg"},
		},
		{
			name: "a Live Photo, its video under both of the app's names",
			files: []string{
				"2026-12-26/IMG_9513.HEIC", "2026-12-26/Live/IMG_9513.HEIC.MOV", "2026-12-26/Live/IMG_9513.MOV",
			},
			items: []string{"original live_photo_image 2026-12-26/IMG_9513.HEIC + live_original live_photo_video 2026-12-26/Live/IMG_9513.HEIC.MOV"},
		},
		{
			name:  "an edited Live Photo in a structure without folders by type",
			files: []string{"IMG_1.HEIC", "IMG_1.AAE", "IMG_E1.HEIC", "IMG_1.MOV"},
			items: []string{"original live_photo_image IMG_1.HEIC + adjusted live_photo_image IMG_E1.HEIC + live_original live_photo_video IMG_1.MOV"},
		},
		{
			name:  "a video",
			files: []string{"2026-12-24/Video/IMG_9501.MOV"},
			items: []string{"original video 2026-12-24/Video/IMG_9501.MOV"},
		},
		{
			name:  "a video and a photo of the same number on two days",
			files: []string{"2026-01-01/IMG_1.HEIC", "2026-01-02/Video/IMG_1.MOV"},
			items: []string{"original photo 2026-01-01/IMG_1.HEIC", "original video 2026-01-02/Video/IMG_1.MOV"},
		},
		{
			name:    "an edit and a Live Photo video before their photo",
			files:   []string{"d/IMG_1.AAE", "d/IMG_E1.HEIC", "d/Live/IMG_2.MOV"},
			waiting: []string{"d/IMG_E1.HEIC", "d/Live/IMG_2.MOV"},
		},
		{
			name:  "a photo that is only named like an edit",
			files: []string{"d/IMG_E1.HEIC"},
			items: []string{"original photo d/IMG_E1.HEIC"},
		},
		{
			name:  "a video that could belong to two photos",
			files: []string{"d/IMG_1.HEIC", "d/IMG_1.JPG", "d/Live/IMG_1.MOV"},
			items: []string{"original photo d/IMG_1.HEIC", "original photo d/IMG_1.JPG"},
			// Which one it belongs to is not known, so it is not guessed.
			waiting: []string{"d/Live/IMG_1.MOV"},
		},
		{
			name: "Syncthing's own files",
			files: []string{
				".stfolder/syncthing-folder-753f0d.txt", ".stversions/d/IMG_1.HEIC", ".stignore",
				"d/.syncthing.IMG_2.HEIC.tmp", "d/~syncthing~IMG_3.HEIC.tmp",
			},
		},
		{
			name:    "a file of an unknown kind",
			files:   []string{"d/IMG_1.HEIC", "d/IMG_1.xyz"},
			items:   []string{"original photo d/IMG_1.HEIC"},
			unknown: []string{"d/IMG_1.xyz"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, err := Scan(folder(tt.files...))
			if err != nil {
				t.Fatal(err)
			}
			var items []string
			for _, i := range l.Items {
				items = append(items, shape(i))
				if !i.Original.ModTime.Equal(taken) || i.Original.Size != int64(len(i.Original.Path)) {
					t.Errorf("%s: %d bytes taken %s", i.Original.Path, i.Original.Size, i.Original.ModTime)
				}
			}
			if !slices.Equal(items, tt.items) {
				t.Errorf("items = %q\nwant    %q", items, tt.items)
			}
			if !slices.Equal(l.Waiting, tt.waiting) || !slices.Equal(l.Unknown, tt.unknown) {
				t.Errorf("waiting %q, unknown %q; want %q, %q", l.Waiting, l.Unknown, tt.waiting, tt.unknown)
			}
		})
	}
}
