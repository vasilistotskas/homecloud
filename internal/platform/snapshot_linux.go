package platform

import (
	"fmt"
	"path/filepath"
)

// SnapshotPath is the path restic gives the file at the absolute path p
// inside a snapshot: p itself, cleaned.
func SnapshotPath(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%q is not an absolute path", p)
	}
	return filepath.Clean(p), nil
}
