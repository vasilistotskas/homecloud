// Package tool verifies pinned external executables.
package tool

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/vasilistotskas/homecloud/internal/platform"
)

// Pin describes an external executable whose exact version is required.
type Pin struct {
	// Name is a human-readable label used in errors.
	Name string
	// Binary is the absolute path to the executable.
	Binary string
	// Args prints the version (for example "--version").
	Args []string
	// Pattern extracts the version from the output; its first submatch is the version.
	Pattern *regexp.Regexp
	// Want is the exact required version.
	Want string
}

// versionTimeout is long because the agent asks for versions as it starts at
// logon: right after a boot, with the disk busy and the antivirus reading
// each large program before its first run, one took over 15 s to answer.
const versionTimeout = 2 * time.Minute

// Version runs the binary and returns the version it reports.
func (p Pin) Version(ctx context.Context) (string, error) {
	return p.version(ctx, versionTimeout)
}

func (p Pin) version(ctx context.Context, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out, err := platform.Command(ctx, p.Binary, p.Args...).CombinedOutput()
	if err != nil {
		// A program ended for taking too long reports only how it was ended
		// ("exit status 1" on Windows).
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("%s: %s gave no version within %s: %w", p.Name, p.Binary, timeout, ctx.Err())
		}
		return "", fmt.Errorf("%s: run %s: %w", p.Name, p.Binary, err)
	}
	m := p.Pattern.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("%s: unrecognised version output %q", p.Name, firstLine(out))
	}
	return string(m[1]), nil
}

// Check returns an error unless the binary reports exactly the pinned version.
func (p Pin) Check(ctx context.Context) error {
	got, err := p.Version(ctx)
	if err != nil {
		return err
	}
	if got != p.Want {
		return fmt.Errorf("%s: version %s found, %s required", p.Name, got, p.Want)
	}
	return nil
}

func firstLine(b []byte) string {
	for i, c := range b {
		if c == '\n' || c == '\r' {
			return string(b[:i])
		}
	}
	return string(b)
}
