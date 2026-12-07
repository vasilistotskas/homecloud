package restic

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/platform"
)

func TestStderrLogKeepsExitAndErrorMessages(t *testing.T) {
	var l stderrLog
	// restic's lines, split across writes as a pipe may deliver them.
	stream := `not json
{"message_type":"error","error":{"message":"open E:\\a.jpg: access denied"},"during":"archival","item":"E:\\a.jpg"}
{"message_type":"error","message":"pack 0031 contains 2 errors"}
{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}`
	for chunk := range slices.Chunk([]byte(stream), 7) {
		if _, err := l.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	l.close()
	if l.exit == nil || l.exit.Code != 12 || l.exit.Message != "Fatal: wrong password or no key found" {
		t.Fatalf("exit = %+v", l.exit)
	}
	errs, dropped := l.Errors()
	want := []string{`E:\a.jpg: open E:\a.jpg: access denied`, "pack 0031 contains 2 errors"}
	if !slices.Equal(errs, want) || dropped != 0 {
		t.Fatalf("errors = %q (%d dropped), want %q", errs, dropped, want)
	}
}

func TestStderrLogBoundsErrors(t *testing.T) {
	var l stderrLog
	for range maxErrors + 3 {
		if _, err := l.Write([]byte(`{"message_type":"error","message":"x"}` + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if errs, dropped := l.Errors(); len(errs) != maxErrors || dropped != 3 {
		t.Fatalf("kept %d, dropped %d", len(errs), dropped)
	}
}

func TestLineWriterSplitsLines(t *testing.T) {
	var got []string
	w := lineWriter(func(b []byte) { got = append(got, string(b)) })
	for _, part := range []string{`{"a":`, "1}\n{\"b\"", ":2}\r\n", `{"c":3}`} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	w.flush()
	if want := []string{`{"a":1}`, `{"b":2}`, `{"c":3}`}; !slices.Equal(got, want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestPinsNeedRcloneOnlyBehindRclone(t *testing.T) {
	local := config.Offsite{Repository: "/srv/restic", ResticBinary: "/opt/restic", ResticVersion: "0.20.0"}
	if pins := Pins(local); len(pins) != 1 || pins[0].Name != "restic" {
		t.Fatalf("local repository pins = %+v", pins)
	}
	remote := local
	remote.Repository, remote.RcloneBinary, remote.RcloneVersion = "rclone:drive:homecloud", "/opt/rclone", "1.76.0"
	pins := Pins(remote)
	if len(pins) != 2 || pins[1].Name != "rclone" || pins[1].Want != "1.76.0" {
		t.Fatalf("rclone repository pins = %+v", pins)
	}
	for _, out := range []string{"restic 0.20.0 compiled with go1.27.4 on windows/amd64\n"} {
		if m := pins[0].Pattern.FindStringSubmatch(out); m == nil || m[1] != "0.20.0" {
			t.Fatalf("restic version not read from %q", out)
		}
	}
	if m := pins[1].Pattern.FindStringSubmatch("rclone v1.76.0\n- os/version: Microsoft Windows 11\n"); m == nil || m[1] != "1.76.0" {
		t.Fatal("rclone version not read")
	}
}

func TestNewPasswordKeepsAnExistingOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), PasswordFile)
	created, err := NewPassword(path)
	if err != nil || !created {
		t.Fatalf("first password: created %v, %v", created, err)
	}
	first, err := os.ReadFile(path) //nolint:gosec // the test's own temporary file
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(first))) != 43 {
		t.Fatalf("password is %d characters, want 43 (256 bits, base64url)", len(strings.TrimSpace(string(first))))
	}
	created, err = NewPassword(path)
	if err != nil || created {
		t.Fatalf("second call: created %v, %v", created, err)
	}
	if again, _ := os.ReadFile(path); !bytes.Equal(again, first) { //nolint:gosec // the test's own temporary file
		t.Fatal("an existing password was replaced")
	}
}

// testRepo returns a repository behind rclone's local backend in a temporary
// folder, with a new password, using the restic and rclone the environment
// names (HOMECLOUD_TEST_RESTIC, HOMECLOUD_TEST_RCLONE); the test is skipped
// without them.
func testRepo(t *testing.T) Repo {
	t.Helper()
	restic, rclone := os.Getenv("HOMECLOUD_TEST_RESTIC"), os.Getenv("HOMECLOUD_TEST_RCLONE")
	if restic == "" || rclone == "" {
		t.Skip("set HOMECLOUD_TEST_RESTIC and HOMECLOUD_TEST_RCLONE to the restic and rclone binaries")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, RcloneConfigFile)
	if err := os.WriteFile(conf, []byte("[local]\ntype = local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(dir, PasswordFile)
	if _, err := NewPassword(pw); err != nil {
		t.Fatal(err)
	}
	return Repo{
		Binary: restic, Rclone: rclone, RcloneConfig: conf, PasswordFile: pw,
		Repository: "rclone:local:" + filepath.ToSlash(filepath.Join(dir, "repo")),
		CacheDir:   filepath.Join(dir, "cache"),
	}
}

func TestRealRepository(t *testing.T) {
	repo := testRepo(t)
	ctx := t.Context()
	switch exists, err := repo.Exists(ctx); {
	case err != nil:
		t.Fatal(err)
	case exists:
		t.Fatal("a repository exists before init")
	}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if exists, err := repo.Exists(ctx); err != nil || !exists {
		t.Fatalf("after init: exists %v, %v", exists, err)
	}

	// Names that are pattern characters to restic, and decomposed Unicode
	// as Apple writes it.
	src := t.TempDir()
	files := map[string]string{
		"Photos/2024/06/IMG_0001 [edited].HEIC":                    "photo",
		"Drive/iCloud Drive/Re\u0301sume\u0301 [final] {v2}.pages": "drive",
		"skip/me.tmp": "left out",
	}
	for name, content := range files {
		p := filepath.Join(src, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := repo.Backup(ctx, "homecloud", []string{src}, []string{filepath.Join(src, "skip")})
	sum := res.Summary
	if err != nil || sum.SnapshotID == "" || sum.FilesNew != 2 || len(res.Errors) != 0 {
		t.Fatalf("backup: %+v, %v", res, err)
	}
	for name, content := range files {
		path, pathErr := platform.SnapshotPath(filepath.Join(src, filepath.FromSlash(name)))
		if pathErr != nil {
			t.Fatal(pathErr)
		}
		var out bytes.Buffer
		dumpErr := repo.Dump(ctx, sum.SnapshotID, path, &out)
		switch {
		case strings.HasPrefix(name, "skip/"):
			if !errors.Is(dumpErr, ErrNotFound) {
				t.Fatalf("dump of an excluded file: %v", dumpErr)
			}
		case dumpErr != nil:
			t.Fatalf("dump %s: %v", name, dumpErr)
		case out.String() != content:
			t.Fatalf("dump %s = %q, want %q", name, out.String(), content)
		}
	}
	againRes, err := repo.Backup(ctx, "homecloud", []string{src}, []string{filepath.Join(src, "skip")})
	again := againRes.Summary
	if err != nil || again.FilesNew != 0 || again.FilesUnmodified != 2 || again.SnapshotID == sum.SnapshotID {
		t.Fatalf("second backup: %+v, %v", again, err)
	}
	if check, msgs, checkErr := repo.Check(ctx, "1/1"); checkErr != nil || check.NumErrors != 0 || len(msgs) != 0 {
		t.Fatalf("check: %+v %q %v", check, msgs, checkErr)
	}
	if err = repo.Unlock(ctx); err != nil {
		t.Fatal(err)
	}

	wrong := repo
	wrong.PasswordFile = filepath.Join(t.TempDir(), "other")
	if _, err = NewPassword(wrong.PasswordFile); err != nil {
		t.Fatal(err)
	}
	if _, err = wrong.Exists(ctx); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("another password: %v, want ErrWrongPassword", err)
	}

	// Damage every pack: the check reports it, as findings, not as an error.
	corruptPacks(t, strings.TrimPrefix(repo.Repository, "rclone:local:"))
	check, msgs, err := repo.Check(ctx, "1/1")
	if err != nil || check.NumErrors == 0 || len(check.BrokenPacks) == 0 || len(msgs) == 0 {
		t.Fatalf("check of damaged packs: %+v %q %v", check, msgs, err)
	}
	// restic never restores altered bytes: a file either fails to restore or
	// comes back intact (its blob may lie outside the damaged byte).
	path, err := platform.SnapshotPath(filepath.Join(src, "Photos", "2024", "06", "IMG_0001 [edited].HEIC"))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if err := repo.Dump(ctx, sum.SnapshotID, path, h); err == nil {
		want := sha256.Sum256([]byte("photo"))
		if got := hex.EncodeToString(h.Sum(nil)); got != hex.EncodeToString(want[:]) {
			t.Fatalf("restored %s from a damaged repository without an error", got)
		}
	}
}

func TestRealBackupReportsUnreadableFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes do not make a file unreadable on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	repo := testRepo(t)
	ctx := t.Context()
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	locked := filepath.Join(src, "locked.jpg")
	if err := os.WriteFile(locked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ok.jpg"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	res, err := repo.Backup(ctx, "homecloud", []string{src}, nil)
	if !errors.Is(err, ErrSourceUnread) || res.Summary.SnapshotID == "" || len(res.Errors) != 1 ||
		!strings.Contains(res.Errors[0], "locked.jpg") {
		t.Fatalf("backup with an unreadable file: %+v, %v", res, err)
	}
}

// check also writes a summary with num_errors when it cannot run at all;
// that is an error, never damage.
func TestRealCheckFailureIsNotDamage(t *testing.T) {
	repo := testRepo(t)
	ctx := t.Context()
	if _, _, err := repo.Check(ctx, "1/1"); !errors.Is(err, ErrNoRepository) {
		t.Fatalf("check without a repository: %v", err)
	}
	if err := repo.Init(ctx); err != nil {
		t.Fatal(err)
	}
	wrong := repo
	wrong.PasswordFile = filepath.Join(t.TempDir(), "other")
	if _, err := NewPassword(wrong.PasswordFile); err != nil {
		t.Fatal(err)
	}
	if _, _, err := wrong.Check(ctx, "1/1"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("check with another password: %v", err)
	}
}

// corruptPacks flips a byte in the middle of every pack file of the local
// repository at dir.
func corruptPacks(t *testing.T, dir string) {
	t.Helper()
	packs, err := filepath.Glob(filepath.Join(dir, "data", "*", "*"))
	if err != nil || len(packs) == 0 {
		t.Fatalf("packs: %v %v", packs, err)
	}
	for _, p := range packs {
		data, err := os.ReadFile(p) //nolint:gosec // a pack of the test's own repository
		if err != nil {
			t.Fatal(err)
		}
		data[len(data)/2] ^= 0xff
		if err := os.WriteFile(p, data, 0o600); err != nil { //nolint:gosec // a pack of the test's own repository
			t.Fatal(err)
		}
	}
}
