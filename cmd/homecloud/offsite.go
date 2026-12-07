package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/restic"
)

func offsiteCommands() []*command {
	return []*command{{
		name:  "offsite",
		usage: "the encrypted off-site copy of the archive (README, \"Off-site copy\")",
		subs: []*command{{
			name: "init",
			usage: "create the off-site repository [offsite] names, and its password in this account's state folder " +
				"when there is none (save it in your password manager: without it the copy cannot be restored)",
			define: func(*flags) action { return runOffsiteInit },
		}},
	}}
}

// runOffsiteInit creates the repository's password, unless one is saved
// already, and the repository, unless it exists. It never prints the password.
func runOffsiteInit(ctx context.Context, c *call) error {
	cfg, err := loadConfig(c)
	if err != nil {
		return err
	}
	if !cfg.Offsite.Enabled() {
		return errors.New("the config has no [offsite] section: add it first (README, \"Off-site copy\")")
	}
	repo, err := restic.Configured(cfg.Offsite)
	if err != nil {
		return err
	}
	state := filepath.Dir(repo.PasswordFile)
	if err = os.MkdirAll(state, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", state, err)
	}
	if _, err = platform.MakePrivate(state); err != nil {
		return err
	}
	if repo.RcloneConfig != "" {
		_, err = os.Stat(repo.RcloneConfig)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("rclone has no configuration at %s yet: create its remote first (README, \"Off-site copy\")", repo.RcloneConfig)
		case err != nil:
			return fmt.Errorf("read rclone's configuration: %w", err)
		}
	}
	created, err := restic.NewPassword(repo.PasswordFile)
	if err != nil {
		return err
	}
	if created {
		if err = printf(c, "created a new password in %s: save it in your password manager now\n", repo.PasswordFile); err != nil {
			return err
		}
	}
	exists, err := repo.Exists(ctx)
	switch {
	case err != nil:
		return err
	case exists:
		return printf(c, "the off-site repository %s exists and opens with the saved password\n", cfg.Offsite.Repository)
	}
	if err := repo.Init(ctx); err != nil {
		return err
	}
	return printf(c, "created the off-site repository %s; the agent's next off-site run uploads the archive\n", cfg.Offsite.Repository)
}
