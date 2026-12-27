package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vasilistotskas/homecloud/internal/archive"
)

// PhoneLibrary is the library of the assets an iPhone sent by itself, apart
// from iCloud's. Their added_at is NULL: they were never added to iCloud
// Photos.
const PhoneLibrary = "iPhone"

// InboxFile is a file in the folder the phone delivers to, with its digest.
type InboxFile struct {
	// Path is relative to that folder, '/'-separated.
	Path       string
	SizeBytes  int64
	ModifiedAt time.Time
	SHA256     string
}

// InboxFiles returns the recorded files of the phone's folder by path.
func (db *DB) InboxFiles(ctx context.Context) (out map[string]InboxFile, err error) {
	rows, err := db.r.QueryContext(ctx, `SELECT path, size_bytes, modified_at, sha256 FROM inbox_files`)
	if err != nil {
		return nil, fmt.Errorf("query inbox files: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	out = map[string]InboxFile{}
	for rows.Next() {
		var f InboxFile
		var modified string
		if err = rows.Scan(&f.Path, &f.SizeBytes, &modified, &f.SHA256); err != nil {
			return nil, fmt.Errorf("scan inbox file: %w", err)
		}
		if f.ModifiedAt, err = parseTime(modified); err != nil {
			return nil, fmt.Errorf("inbox file %s: %w", f.Path, err)
		}
		out[f.Path] = f
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inbox files: %w", err)
	}
	return out, nil
}

// RecordInboxFile records f, replacing what was recorded for its path.
func (db *DB) RecordInboxFile(ctx context.Context, f InboxFile) error {
	if _, err := db.w.ExecContext(ctx, `INSERT INTO inbox_files (path, size_bytes, modified_at, sha256) VALUES (?, ?, ?, ?)
		ON CONFLICT (path) DO UPDATE SET size_bytes = excluded.size_bytes, modified_at = excluded.modified_at, sha256 = excluded.sha256`,
		f.Path, f.SizeBytes, formatTime(f.ModifiedAt), f.SHA256); err != nil {
		return fmt.Errorf("record inbox file %s: %w", f.Path, err)
	}
	return nil
}

// ForgetInboxFiles removes the records of paths, which left the folder.
func (db *DB) ForgetInboxFiles(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	return db.inTx(ctx, "forget inbox files", func(tx *sql.Tx) error {
		for _, p := range paths {
			if _, err := tx.ExecContext(ctx, `DELETE FROM inbox_files WHERE path = ?`, p); err != nil {
				return fmt.Errorf("forget inbox file %s: %w", p, err)
			}
		}
		return nil
	})
}

// NewestArrival returns when the newest file of PhoneLibrary was archived, or
// nil when there is none.
func (db *DB) NewestArrival(ctx context.Context) (*time.Time, error) {
	var at string
	// Compared as instants, like NewestAddition.
	err := db.r.QueryRowContext(ctx, `SELECT downloaded_at FROM resources WHERE library = ? AND downloaded_at IS NOT NULL
		ORDER BY unixepoch(downloaded_at, 'subsec') DESC LIMIT 1`, PhoneLibrary).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // nothing has arrived yet
	}
	if err != nil {
		return nil, fmt.Errorf("newest arrival: %w", err)
	}
	t, err := parseTime(at)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// HeldFile is a rendition the ledger records a file for.
type HeldFile struct {
	Key
	LocalPath archive.Path
	SHA256    string
	// Failed: a check found the file damaged.
	Failed bool
	// SetAside: a repair moved the file away, and it has to come again.
	SetAside bool
}

// EachHeldFile calls fn for every rendition with a file, in no order,
// stopping at the first error.
func (db *DB) EachHeldFile(ctx context.Context, fn func(HeldFile) error) (err error) {
	rows, err := db.r.QueryContext(ctx, `
		SELECT r.library, r.asset_id, r.version, r.local_path, r.kei_sha256, r.failure IS NOT NULL, p.set_aside_at IS NOT NULL
		FROM resources r LEFT JOIN rendition_repairs p USING (library, asset_id, version)`)
	if err != nil {
		return fmt.Errorf("query held files: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var h HeldFile
		if err := rows.Scan(&h.Library, &h.AssetID, &h.Version, &h.LocalPath, &h.SHA256, &h.Failed, &h.SetAside); err != nil {
			return fmt.Errorf("scan held file: %w", err)
		}
		if err := fn(h); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate held files: %w", err)
	}
	return nil
}
