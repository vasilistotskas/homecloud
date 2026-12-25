package platformtest

import (
	"os"
	"testing"
)

// Unreadable keeps the file at path from being opened, as a drive that fails
// to read it does, until the returned function is called or the test ends. The
// file stays where it is.
func Unreadable(t *testing.T, path string) (restore func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads every file, whatever its mode")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	restore = func() {
		if err := os.Chmod(path, info.Mode()); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	return restore
}
