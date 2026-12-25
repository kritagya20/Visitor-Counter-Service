package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// ErrSiteExists means the site ID is already taken.
var ErrSiteExists = errors.New("site already exists")

// Totals are a site's counts, including its starting counts, with the settings a page needs to show them.
type Totals struct {
	TotalViews     int64
	UniqueVisitors int64
	RefreshSeconds int
	WindowMinutes  int
}

// claimWindow returns a row only when a new counting window started for the visitor.
const claimWindow = `
INSERT INTO visitor_windows (site_id, visitor_hash, expires_at)
VALUES ($1, $2, now() + make_interval(mins => $3))
ON CONFLICT (site_id, visitor_hash) DO UPDATE
  SET expires_at = EXCLUDED.expires_at
  WHERE visitor_windows.expires_at <= now()`

// removeExpired clears a small batch and skips rows that another visit is using.
const removeExpired = `
DELETE FROM visitor_windows
WHERE (site_id, visitor_hash) IN (
  SELECT site_id, visitor_hash FROM visitor_windows
  WHERE expires_at <= now()
  ORDER BY expires_at
  LIMIT 100
  FOR UPDATE SKIP LOCKED)`

// addToDay counts the visit on today's date in India.
const addToDay = `
INSERT INTO daily_totals (site_id, day, total_views, unique_visitors)
VALUES ($1, (now() AT TIME ZONE 'Asia/Kolkata')::date, 1, $2)
ON CONFLICT (site_id, day) DO UPDATE
  SET total_views = daily_totals.total_views + 1,
      unique_visitors = daily_totals.unique_visitors + EXCLUDED.unique_visitors`

// addToSite returns the new totals, or no row when the site is no longer active.
const addToSite = `
UPDATE sites
SET total_views = total_views + 1, unique_visitors = unique_visitors + $2
WHERE site_id = $1 AND state = 'active'
RETURNING total_views + starting_views, unique_visitors + starting_uniques, refresh_seconds, window_minutes`

// readTotals also answers for a paused site, whose totals stay as they are.
const readTotals = `
SELECT total_views + starting_views, unique_visitors + starting_uniques, refresh_seconds, window_minutes
FROM sites
WHERE site_id = $1 AND state <> 'pending'`

// SiteTotals reads a site's totals without counting anything.
func (s *Store) SiteTotals(ctx context.Context, siteID string) (Totals, error) {
	var totals Totals
	err := s.pool.QueryRow(ctx, readTotals, siteID).
		Scan(&totals.TotalViews, &totals.UniqueVisitors, &totals.RefreshSeconds, &totals.WindowMinutes)
	if errors.Is(err, pgx.ErrNoRows) {
		return Totals{}, visits.ErrUnknownSite
	}
	if err != nil {
		return Totals{}, fmt.Errorf("read totals: %w", err)
	}
	return totals, nil
}

// RecordVisit adds one view, and one unique visitor if a new counting window started.
func (s *Store) RecordVisit(ctx context.Context, site visits.Site, visitorHash []byte) (Totals, error) {
	var totals Totals
	// Everything commits together, so a failure can never leave the numbers disagreeing.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		claim, err := tx.Exec(ctx, claimWindow, site.ID, visitorHash, site.WindowMinutes)
		if isForeignKeyError(err) {
			return visits.ErrUnknownSite
		}
		if err != nil {
			return fmt.Errorf("claim window: %w", err)
		}
		newUnique := claim.RowsAffected()

		if _, err := tx.Exec(ctx, removeExpired); err != nil {
			return fmt.Errorf("remove expired windows: %w", err)
		}
		if _, err := tx.Exec(ctx, addToDay, site.ID, newUnique); err != nil {
			return fmt.Errorf("add to day: %w", err)
		}
		// Last, because every visit to a site waits for this row.
		err = tx.QueryRow(ctx, addToSite, site.ID, newUnique).
			Scan(&totals.TotalViews, &totals.UniqueVisitors, &totals.RefreshSeconds, &totals.WindowMinutes)
		if errors.Is(err, pgx.ErrNoRows) {
			return visits.ErrUnknownSite
		}
		if err != nil {
			return fmt.Errorf("add to site: %w", err)
		}
		return nil
	})
	if err != nil {
		return Totals{}, fmt.Errorf("record visit: %w", err)
	}
	return totals, nil
}

// VerifiedSites lists the sites whose totals anyone may read. Only those that are not paused accept visits.
func (s *Store) VerifiedSites(ctx context.Context) ([]visits.Site, error) {
	rows, err := s.pool.Query(ctx, `SELECT site_id, origin, window_minutes, state = 'paused' FROM sites WHERE state <> 'pending'`)
	if err != nil {
		return nil, fmt.Errorf("list verified sites: %w", err)
	}
	sites, err := pgx.CollectRows(rows, pgx.RowToStructByPos[visits.Site])
	if err != nil {
		return nil, fmt.Errorf("read verified sites: %w", err)
	}
	return sites, nil
}

// AddOwnSite creates an active site for the operator, whose sites need no ownership check.
func (s *Store) AddOwnSite(ctx context.Context, id, origin string, settings visits.Settings) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sites (site_id, origin, state, refresh_seconds, window_minutes, analytics_public)
		VALUES ($1, $2, 'active', $3, $4, $5)`,
		id, origin, settings.RefreshSeconds, settings.WindowMinutes, settings.AnalyticsPublic)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
		return ErrSiteExists
	}
	if err != nil {
		return fmt.Errorf("add site: %w", err)
	}
	return nil
}

// SetStartingCounts replaces the numbers that are added to a site's counted totals.
func (s *Store) SetStartingCounts(ctx context.Context, siteID string, counts visits.StartingCounts) error {
	updated, err := s.pool.Exec(ctx, `UPDATE sites SET starting_views = $2, starting_uniques = $3 WHERE site_id = $1`,
		siteID, counts.Views, counts.Uniques)
	if err != nil {
		return fmt.Errorf("set starting counts: %w", err)
	}
	if updated.RowsAffected() == 0 {
		return visits.ErrUnknownSite
	}
	return nil
}

// isForeignKeyError reports whether a row pointed to a site that does not exist.
func isForeignKeyError(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
