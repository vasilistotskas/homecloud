package platformtest

import (
	"testing"

	"golang.org/x/sys/windows"
)

// Unreadable keeps the file at path from being opened, as a drive that fails
// to read it does, until the returned function is called or the test ends. The
// file stays where it is.
func Unreadable(t *testing.T, path string) (restore func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	// Opened without sharing: every other open is refused.
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	held := true
	restore = func() {
		if held {
			held = false
			if err := windows.CloseHandle(h); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(restore)
	return restore
}
