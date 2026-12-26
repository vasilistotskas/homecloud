package ledger

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vasilistotskas/homecloud/internal/archive"
)

// asBefore0011 closes the ledger at file as an agent before migration 0011
// left it, with the renditions' paths as given, by asset.
func asBefore0011(t *testing.T, db *DB, paths map[string]string) {
	t.Helper()
	ctx := context.Background()
	for asset, p := range paths {
		if _, err := db.w.ExecContext(ctx, `UPDATE resources SET local_path = ? WHERE asset_id = ?`, p, asset); err != nil {
			t.Fatal(err)
		}
	}
	// What migration 0012 added.
	if _, err := db.w.ExecContext(ctx, `DROP TABLE inbox_files; DROP INDEX resources_sha256`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.w.ExecContext(ctx, `PRAGMA user_version = 10`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// Migration 0011 makes the paths relative to the archive and leaves what was
// proven of each file as it was, also when kei's next manifest is ingested.
func TestMigration0011KeepsTheEvidence(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	file := filepath.Join(root, "homecloud.db")
	db, err := Open(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, db, rendition("A", "original", "photo", true))
	pass(t, db, "A", "original", TierContent)
	key := Key{Library: "PrimarySync", AssetID: "A", Version: "original"}
	if err = db.RecordScrub(ctx, key, t0); err != nil {
		t.Fatal(err)
	}
	asBefore0011(t, db, map[string]string{"A": filepath.Join(root, "Photos", "A_original")})

	if db, err = Open(ctx, file); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	if f, err := db.Rendition(ctx, key.Library, key.AssetID, key.Version); err != nil || f.LocalPath != "Photos/A_original" {
		t.Fatalf("migrated to %q, %v", f.LocalPath, err)
	}
	if stats := ingest(t, db, rendition("A", "original", "photo", true)); stats.MovedRenditions+stats.ChangedRenditions+stats.NewRenditions != 0 {
		t.Fatalf("the next ingest found %+v", stats)
	}
	var scrubbed sql.NullString
	if err := db.r.QueryRowContext(ctx, `SELECT last_scrub_at FROM resources`).Scan(&scrubbed); err != nil || !scrubbed.Valid {
		t.Fatalf("the scrub was forgotten: %v, %v", scrubbed, err)
	}
	if got := state(t, db, "A"); got != StateVerified {
		t.Fatalf("state = %s, want verified", got)
	}
}

// A path outside the ledger's own archive is not guessed at: the ledger does
// not open, and keeps every path as it was.
func TestMigration0011RefusesAForeignPath(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	file := filepath.Join(root, "homecloud.db")
	db, err := Open(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, db, rendition("A", "original", "photo", true), rendition("B", "original", "photo", true))
	paths := map[string]string{"A": filepath.Join(root, "Photos", "A.HEIC"), "B": filepath.Join(root+"-old", "Photos", "B.HEIC")}
	asBefore0011(t, db, paths)

	if again, openErr := Open(ctx, file); openErr == nil || !strings.Contains(openErr.Error(), "0011_archive_paths.sql") {
		if openErr == nil {
			_ = again.Close()
		}
		t.Fatalf("Open = %v, want the migration refused", openErr)
	}
	raw, err := sql.Open("sqlite", fileURI(file, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close() //nolint:errcheck // read only
	for asset, want := range paths {
		var got string
		if err := raw.QueryRowContext(ctx, `SELECT local_path FROM resources WHERE asset_id = ?`, asset).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want it unchanged, %q", asset, got, err, want)
		}
	}
}

// Both systems' paths, whichever one runs the test.
func TestMigration0011OnEachSystem(t *testing.T) {
	ctx := context.Background()
	body, err := migrationFS.ReadFile("migrations/0011_archive_paths.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		root, before string
		want         archive.Path
	}{
		{`E:\HomeCloud\`, `E:\HomeCloud\Photos\2024\03\Ταξίδι 1.HEIC`, "Photos/2024/03/Ταξίδι 1.HEIC"},
		{`E:\`, `E:\Photos\Hidden\2024\03\a.MOV`, "Photos/Hidden/2024/03/a.MOV"},
		{`\\nas\archive\`, `\\nas\archive\Photos\a.HEIC`, "Photos/a.HEIC"},
		{"/archive/", `/archive/Photos/2024/03/back\slash.HEIC`, `Photos/2024/03/back\slash.HEIC`},
		{"/", "/Photos/a.HEIC", "Photos/a.HEIC"},
	} {
		db, _ := openTemp(t)
		ingest(t, db, rendition("A", "original", "photo", true))
		if _, err := db.w.ExecContext(ctx, `UPDATE resources SET local_path = ?`, tt.before); err != nil {
			t.Fatal(err)
		}
		if _, err := db.w.ExecContext(ctx, string(body), sql.Named("archive_root", tt.root)); err != nil {
			t.Fatalf("%s: %v", tt.before, err)
		}
		if f, err := db.Rendition(ctx, "PrimarySync", "A", "original"); err != nil || f.LocalPath != tt.want {
			t.Errorf("%s in %s became %q, %v; want %q", tt.before, tt.root, f.LocalPath, err, tt.want)
		}
	}
}
