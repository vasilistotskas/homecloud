package ledger

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/vasilistotskas/homecloud/internal/archive"
)

// ScrubTarget is a verified rendition whose file is re-hashed against the
// checksum recorded when it was downloaded.
type ScrubTarget struct {
	Key
	LocalPath archive.Path
	SizeBytes uint64
	SHA256    string
}

// unconfirmed is true for a verified rendition no scrub has read back since
// its last tier passed (policy.Judge's awaiting scrub). A pass sets
// last_scrub_at to its own time. Compared as instants: the RFC 3339 text has a
// varying number of fractional digits.
const unconfirmed = `(r.last_scrub_at IS NULL OR unixepoch(r.last_scrub_at, 'subsec') <= max(
	unixepoch(r.verified_content_at, 'subsec'),
	coalesce(unixepoch(r.verified_structure_at, 'subsec'), 0),
	coalesce(unixepoch(r.verified_probe_at, 'subsec'), 0)))`

// ScrubBatch returns the verified renditions no scrub has read back yet, all
// of them, then the share fraction (0, 1] of the others, those whose content
// was confirmed longest ago first; and the number of renditions eligible for
// scrubbing. So a new file is proven by the next scrub, and every other one is
// re-checked within 1/fraction runs.
func (db *DB) ScrubBatch(ctx context.Context, fraction float64) (_ []ScrubTarget, eligible int, err error) {
	var fresh int
	if countErr := db.r.QueryRowContext(ctx, `
		SELECT count(*), count(*) FILTER (WHERE `+unconfirmed+`) FROM resources r JOIN assets a USING (library, asset_id)
		WHERE a.state = ? AND r.failure IS NULL`, StateVerified).Scan(&eligible, &fresh); countErr != nil {
		return nil, 0, fmt.Errorf("count scrub candidates: %w", countErr)
	}
	limit, err := scrubLimit(eligible-fresh, fraction)
	if err != nil {
		return nil, 0, err
	}
	limit += fresh

	rows, err := db.r.QueryContext(ctx, `
		SELECT r.library, r.asset_id, r.version, r.local_path, r.size_bytes, r.kei_sha256
		FROM resources r JOIN assets a USING (library, asset_id)
		WHERE a.state = ? AND r.failure IS NULL
		ORDER BY `+unconfirmed+` DESC, r.last_scrub_at NULLS FIRST, r.library, r.asset_id, r.version
		LIMIT ?`, StateVerified, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("query scrub batch: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()

	out := make([]ScrubTarget, 0, limit)
	for rows.Next() {
		var t ScrubTarget
		var size int64
		if err := rows.Scan(&t.Library, &t.AssetID, &t.Version, &t.LocalPath, &size, &t.SHA256); err != nil {
			return nil, 0, fmt.Errorf("scan scrub batch: %w", err)
		}
		t.SizeBytes = uint64(size) //nolint:gosec // CHECK (size_bytes >= 0) in schema
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate scrub batch: %w", err)
	}
	return out, eligible, nil
}

// RecordScrub records that k's file still matched its checksum at now.
func (db *DB) RecordScrub(ctx context.Context, k Key, now time.Time) error {
	res, err := db.w.ExecContext(ctx, `UPDATE resources SET last_scrub_at = ?
		WHERE library = ? AND asset_id = ? AND version = ?`, formatTime(now), k.Library, k.AssetID, k.Version)
	if err != nil {
		return fmt.Errorf("record scrub for %v: %w", k, err)
	}
	if n, nerr := res.RowsAffected(); nerr != nil || n != 1 {
		return errors.Join(fmt.Errorf("record scrub for %v: rendition not found", k), nerr)
	}
	return nil
}

// ClearScrub forgets that k's file matched its checksum at the last scrub,
// because it could not be read since. The next scrub checks it first.
func (db *DB) ClearScrub(ctx context.Context, k Key) error {
	if _, err := db.w.ExecContext(ctx, `UPDATE resources SET last_scrub_at = NULL
		WHERE library = ? AND asset_id = ? AND version = ?`, k.Library, k.AssetID, k.Version); err != nil {
		return fmt.Errorf("clear scrub of %v: %w", k, err)
	}
	return nil
}

// scrubLimit is how many of eligible files one scrub run re-checks: the share
// fraction, rounded up so that every file is covered within ceil(1/fraction)
// runs.
func scrubLimit(eligible int, fraction float64) (int, error) {
	if fraction <= 0 || fraction > 1 {
		return 0, fmt.Errorf("scrub fraction %v outside (0, 1]", fraction)
	}
	return int(math.Ceil(float64(eligible) * fraction)), nil
}
