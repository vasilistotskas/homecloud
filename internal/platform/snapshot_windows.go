package platform

import (
	"fmt"
	"path/filepath"
	"strings"
)

// SnapshotPath is the path restic gives the file at the absolute path p
// inside a snapshot: the drive letter becomes the first directory, without
// its colon, and separators become slashes (E:\HomeCloud\a.jpg is
// /E/HomeCloud/a.jpg; restic internal/archiver/tree.go, pathComponents, at
// v0.20.0). Only drive-letter paths are accepted.
func SnapshotPath(p string) (string, error) {
	vol := filepath.VolumeName(p)
	if len(vol) != 2 || vol[1] != ':' || !filepath.IsAbs(p) {
		return "", fmt.Errorf("%q is not an absolute path on a drive letter", p)
	}
	rest := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)[2:]), "/")
	if rest == "" {
		return "/" + vol[:1], nil
	}
	return "/" + vol[:1] + "/" + rest, nil
}
