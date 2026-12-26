package main

import (
	"context"
	"errors"

	"github.com/vasilistotskas/homecloud/internal/takeout"
)

func googlePhotosCommands() []*command {
	return []*command{{
		name:  "google-photos",
		usage: "bring in photos from Google Photos (README, \"Photos from Google Photos\")",
		subs: []*command{{
			name:  "unpack",
			usage: "unpack a Google Takeout export of Google Photos into iphone_photos.inbox; the agent's next sync archives what is new",
			define: func(f *flags) action {
				from := f.requiredString("from", "the `folder` that holds the export's .zip files, all of them")
				return func(ctx context.Context, c *call) error { return runGooglePhotosUnpack(ctx, c, *from) }
			},
		}},
	}}
}

func runGooglePhotosUnpack(ctx context.Context, c *call, from string) (err error) {
	cfg, err := loadConfig(c)
	if err != nil {
		return err
	}
	if !cfg.IPhonePhotos.Enabled() {
		return errors.New("the config has no [iphone_photos] section: add it first (README, \"Photos straight from the iPhone\")")
	}
	export, err := takeout.Open(from)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, export.Close()) }()
	if err = printf(c, "%s: %d photos (%d with the video of a Live Photo, %d edited) and %d videos, %.1f GB\n", export.ID,
		export.Photos, export.LiveVideos, export.Edits, export.Videos, float64(export.Bytes)/1e9); err != nil {
		return err
	}
	folder, err := export.Unpack(ctx, cfg.IPhonePhotos.Inbox)
	if err != nil {
		return err
	}
	return printf(c, "unpacked to %s; the agent's next sync archives what is new\n", folder)
}
