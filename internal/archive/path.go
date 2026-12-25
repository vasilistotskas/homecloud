package archive

import (
	"fmt"
	"path/filepath"
)

// Path is a file in the archive as the ledger records it: relative to
// storage.root, with '/' between folders ("Photos/2024/03/IMG_1.HEIC"). It
// stays true when the archive moves to another drive, computer or operating
// system, so what was proven of the file moves along.
type Path string

// Rel is file, an absolute path, as a Path of the archive at root.
func Rel(root, file string) (Path, error) {
	rel, err := filepath.Rel(root, file)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is not inside the archive %s", file, root)
	}
	return Path(filepath.ToSlash(rel)), nil
}

// In is where p is on this computer, whose archive is at root.
func (p Path) In(root string) string { return filepath.Join(root, p.OS()) }

// OS is p with this operating system's separators, for an os.Root opened on
// the archive.
func (p Path) OS() string { return filepath.FromSlash(string(p)) }
