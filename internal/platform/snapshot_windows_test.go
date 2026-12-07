package platform

import "testing"

func TestSnapshotPath(t *testing.T) {
	for in, want := range map[string]string{
		`E:\HomeCloud\Photos\2024\06\a.JPG`: "/E/HomeCloud/Photos/2024/06/a.JPG",
		`E:\HomeCloud\iPhone backups\x`:     "/E/HomeCloud/iPhone backups/x",
		`C:\Users\me\..\me\ledger.db`:       "/C/Users/me/ledger.db",
		`E:\`:                               "/E",
	} {
		got, err := SnapshotPath(in)
		if err != nil || got != want {
			t.Errorf("SnapshotPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`HomeCloud\a`, `\server\share\a`, `E:relative`} {
		if got, err := SnapshotPath(in); err == nil {
			t.Errorf("SnapshotPath(%q) = %q, want an error", in, got)
		}
	}
}
