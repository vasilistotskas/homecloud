package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/health"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/policy"
)

// SafeToDelete is the report of iCloud Photos items whose archived copy is
// proven (policy.Judge), which the owner may delete in Apple's Photos app.
// It is read only: homecloud deletes nothing.
type SafeToDelete struct {
	// Withheld says why no item is listed even if some qualify; empty when
	// the report stands.
	Withheld string
	// Offsite: an off-site copy is configured, so it is part of the rule.
	Offsite bool
	// Counts is the number of assets archived from iCloud per verdict.
	Counts map[policy.Verdict]int
	// Items are the eligible assets, newest first; none when Withheld.
	Items []ledger.ArchivedAsset
}

// ArchivedAssets is the ledger query the report reads.
type ArchivedAssets interface {
	EachArchivedAsset(ctx context.Context, fn func(ledger.ArchivedAsset) error) error
}

// SafeToDeleteLedger is what the report is judged from.
type SafeToDeleteLedger interface {
	ArchivedAssets
	OffsiteRuns
}

// BuildSafeToDelete judges every archived asset at now. Nothing is listed
// while the archive drive's health, as last checked in storage, is not OK or
// was checked too long ago, or while a configured off-site copy is missing,
// out of date or damaged; Withheld then says why.
func BuildSafeToDelete(ctx context.Context, db SafeToDeleteLedger, cfg *config.Config, storage health.Report, now time.Time) (SafeToDelete, error) {
	r := SafeToDelete{Counts: map[policy.Verdict]int{}, Offsite: cfg.Offsite.Enabled()}
	switch age := now.Sub(storage.CheckedAt); {
	case storage.State == "":
		r.Withheld = "the archive drive's health has not been checked since the agent started"
	case storage.State != health.StateOK:
		r.Withheld = fmt.Sprintf("the archive drive's health is %s: %s", storage.State, strings.Join(storage.Reasons, "; "))
	case age > cfg.SafeToDelete.HealthMaxAge.Std():
		r.Withheld = fmt.Sprintf("the archive drive's health was last checked at %s", storage.CheckedAt.UTC().Format(time.RFC3339))
	}
	var copiedAt *time.Time
	if r.Offsite {
		at, problem, err := offsiteCopied(ctx, db, cfg.Offsite, now)
		if err != nil {
			return SafeToDelete{}, fmt.Errorf("safe-to-delete report: %w", err)
		}
		copiedAt = &at
		if r.Withheld == "" {
			r.Withheld = problem
		}
	}
	addedBefore := now.Add(-cfg.SafeToDelete.MinAge.Std())
	err := db.EachArchivedAsset(ctx, func(a ledger.ArchivedAsset) error {
		if a.Library == ledger.PhoneLibrary {
			return nil // the phone sent it: it is not in iCloud
		}
		v := policy.Judge(a, addedBefore, copiedAt)
		r.Counts[v]++
		if v == policy.Eligible && r.Withheld == "" {
			r.Items = append(r.Items, a)
		}
		return nil
	})
	if err != nil {
		return SafeToDelete{}, fmt.Errorf("safe-to-delete report: %w", err)
	}
	return r, nil
}

// offsiteCopied is when the last good off-site run began (zero before the
// first) and why that copy cannot be relied on now, empty when it can.
func offsiteCopied(ctx context.Context, db OffsiteRuns, cfg config.Offsite, now time.Time) (at time.Time, problem string, err error) {
	good, err := db.LastOKRun(ctx, OffsiteRunKind)
	if errors.Is(err, ledger.ErrNotFound) {
		return time.Time{}, "the off-site copy has not been completed and checked yet", nil
	}
	if err != nil {
		return time.Time{}, "", err
	}
	// The last run that got to the end, which found damage unless it is the good one.
	last, err := db.LastCompletedRun(ctx, OffsiteRunKind)
	if err != nil {
		return time.Time{}, "", err
	}
	switch {
	case last.ID > good.ID:
		problem = "the last check of the off-site copy found a problem"
	case now.Sub(*good.FinishedAt) >= cfg.StaleAfter.Std(): // successful runs are finished
		problem = "the off-site copy is out of date"
	}
	return good.StartedAt, problem, nil
}

// Bytes is the size of the listed items' archived files: about the iCloud
// space deleting them frees, as iCloud stores the same files.
func (r SafeToDelete) Bytes() int64 {
	var n int64
	for _, a := range r.Items {
		n += a.SizeBytes()
	}
	return n
}

// MonthTotal is the listed items taken in one calendar month.
type MonthTotal struct {
	// Year and Month are zero for items iCloud gave no capture time for.
	Year   int
	Month  time.Month
	Assets int
	Bytes  int64
}

// Months totals the listed items by the month they were taken in loc,
// newest first, items without a capture time last.
func (r SafeToDelete) Months(loc *time.Location) []MonthTotal {
	byMonth := map[[2]int]*MonthTotal{}
	for _, a := range r.Items {
		var k [2]int
		if a.CreatedAt != nil {
			t := a.CreatedAt.In(loc)
			k = [2]int{t.Year(), int(t.Month())}
		}
		m, ok := byMonth[k]
		if !ok {
			m = &MonthTotal{Year: k[0], Month: time.Month(k[1])}
			byMonth[k] = m
		}
		m.Assets++
		m.Bytes += a.SizeBytes()
	}
	out := make([]MonthTotal, 0, len(byMonth))
	for _, m := range byMonth {
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b MonthTotal) int {
		if c := cmp.Compare(b.Year, a.Year); c != 0 {
			return c
		}
		return cmp.Compare(b.Month, a.Month)
	})
	return out
}
