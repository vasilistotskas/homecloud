package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// EventOffsiteMismatch is recorded when a file restored from an off-site
// snapshot did not match the ledger's SHA-256, or the snapshot did not hold
// it. The detail names the snapshot, the file (relative to storage.root) and
// why.
const EventOffsiteMismatch = "offsite_mismatch"

// OffsitePhotos returns up to n verified Photos renditions without a recorded
// failure, those checked against the off-site copy longest ago (never first).
func (db *DB) OffsitePhotos(ctx context.Context, n int) (_ []ScrubTarget, err error) {
	rows, err := db.r.QueryContext(ctx, `
		SELECT r.library, r.asset_id, r.version, r.local_path, r.size_bytes, r.kei_sha256
		FROM resources r JOIN assets a USING (library, asset_id)
		WHERE a.state = ? AND r.failure IS NULL
		ORDER BY r.offsite_checked_at NULLS FIRST, r.library, r.asset_id, r.version
		LIMIT ?`, StateVerified, n)
	if err != nil {
		return nil, fmt.Errorf("query off-site photos sample: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var out []ScrubTarget
	for rows.Next() {
		var t ScrubTarget
		var size int64
		if err := rows.Scan(&t.Library, &t.AssetID, &t.Version, &t.LocalPath, &size, &t.SHA256); err != nil {
			return nil, fmt.Errorf("scan off-site photos sample: %w", err)
		}
		t.SizeBytes = uint64(size) //nolint:gosec // CHECK (size_bytes >= 0) in schema
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate off-site photos sample: %w", err)
	}
	return out, nil
}

// OffsiteDriveFiles returns up to n archived iCloud Drive files whose copy is
// not damaged, those checked against the off-site copy longest ago first.
func (db *DB) OffsiteDriveFiles(ctx context.Context, n int) (_ []DriveFile, err error) {
	rows, err := db.r.QueryContext(ctx, `SELECT `+driveFileColumns+` FROM icloud_drive_files WHERE damaged_at IS NULL
		ORDER BY offsite_checked_at NULLS FIRST, drivewsid LIMIT ?`, n)
	if err != nil {
		return nil, fmt.Errorf("query off-site drive sample: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var out []DriveFile
	for rows.Next() {
		f, scanErr := scanDriveFile(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate off-site drive sample: %w", err)
	}
	return out, nil
}

// OffsiteIPhoneCopy returns the iPhone backup copy with no damaged files that
// was checked against the off-site copy longest ago (never first), or
// ErrNotFound when there is none.
func (db *DB) OffsiteIPhoneCopy(ctx context.Context) (IPhoneBackupCopy, error) {
	var c IPhoneBackupCopy
	var created string
	var verified sql.NullString
	err := db.r.QueryRowContext(ctx, `SELECT udid, stamp, device_name, files, bytes, copied_bytes, created_at,
		verified_at, damaged_files FROM iphone_backup_copies WHERE damaged_files = 0
		ORDER BY offsite_checked_at NULLS FIRST, udid, stamp LIMIT 1`).Scan(
		&c.UDID, &c.Stamp, &c.DeviceName, &c.Files, &c.Bytes, &c.CopiedBytes, &created, &verified, &c.DamagedFiles)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return IPhoneBackupCopy{}, fmt.Errorf("off-site iPhone copy sample: %w", ErrNotFound)
	case err != nil:
		return IPhoneBackupCopy{}, fmt.Errorf("query off-site iPhone copy sample: %w", err)
	}
	if c.CreatedAt, err = parseTime(created); err != nil {
		return IPhoneBackupCopy{}, err
	}
	if c.VerifiedAt, err = parseNullTime(verified); err != nil {
		return IPhoneBackupCopy{}, err
	}
	return c, nil
}

// OffsiteTarget names a sampled file for recording its check.
type OffsiteTarget struct {
	// Photos: the rendition. Drive: Library DriveLibrary and AssetID its
	// drivewsid. iPhone backup copies: empty Library, and the copy below.
	Key
	UDID, Stamp string
}

// RecordOffsiteChecked records that t's file was restored from an off-site
// snapshot at now and matched its SHA-256.
func (db *DB) RecordOffsiteChecked(ctx context.Context, t OffsiteTarget, now time.Time) error {
	var query string
	var args []any
	switch t.Library {
	case "":
		query, args = `UPDATE iphone_backup_copies SET offsite_checked_at = ? WHERE udid = ? AND stamp = ?`,
			[]any{formatTime(now), t.UDID, t.Stamp}
	case DriveLibrary:
		query, args = `UPDATE icloud_drive_files SET offsite_checked_at = ? WHERE drivewsid = ?`,
			[]any{formatTime(now), t.AssetID}
	default:
		query, args = `UPDATE resources SET offsite_checked_at = ? WHERE library = ? AND asset_id = ? AND version = ?`,
			[]any{formatTime(now), t.Library, t.AssetID, t.Version}
	}
	res, err := db.w.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("record off-site check of %+v: %w", t, err)
	}
	if n, nerr := res.RowsAffected(); nerr != nil || n != 1 {
		return errors.Join(fmt.Errorf("record off-site check of %+v: not found", t), nerr)
	}
	return nil
}

// RecordOffsiteMismatch appends an offsite_mismatch event for t's file:
// file is its path relative to storage.root, detail adds what the app shows
// (the iCloud Drive path, the iPhone's name).
func (db *DB) RecordOffsiteMismatch(ctx context.Context, t OffsiteTarget, snapshot, file, reason string,
	detail map[string]any, now time.Time,
) error {
	d := map[string]any{"snapshot": snapshot, "file": file, "reason": reason}
	for k, v := range detail {
		d[k] = v
	}
	asset := t.AssetID
	if t.Library == "" {
		asset = ""
	}
	return db.inTx(ctx, "record off-site mismatch", func(tx *sql.Tx) error {
		return appendEvent(ctx, tx, formatTime(now), t.Library, asset, EventOffsiteMismatch, d)
	})
}
