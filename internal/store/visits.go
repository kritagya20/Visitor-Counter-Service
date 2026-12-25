package store

import (
	"context"
	"errors"
	"fmt"
	"time"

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

// giveUpWindow removes the window that this visit has just claimed.
const giveUpWindow = `DELETE FROM visitor_windows WHERE site_id = $1 AND visitor_hash = $2`

// removeExpiredWindows clears a small batch and skips rows that another visit is using.
const removeExpiredWindows = `
DELETE FROM visitor_windows
WHERE (site_id, visitor_hash) IN (
  SELECT site_id, visitor_hash FROM visitor_windows
  WHERE expires_at <= now()
  ORDER BY expires_at
  LIMIT 100
  FOR UPDATE SKIP LOCKED)`

// addToDay counts the visit on the day whose views it used.
const addToDay = `
INSERT INTO daily_totals (site_id, day, total_views, unique_visitors)
VALUES ($1, $2, 1, $3)
ON CONFLICT (site_id, day) DO UPDATE
  SET total_views = daily_totals.total_views + 1,
      unique_visitors = daily_totals.unique_visitors + EXCLUDED.unique_visitors`

// addToLists counts the visit under its country, device and referrer. It must be a statement of its own after
// addToDay. That one makes visits to a site take turns, so this one sees every referrer that is already saved,
// and the limit of 100 a day is exact.
const addToLists = `
INSERT INTO daily_breakdown AS b (site_id, day, dimension, name, total_views)
SELECT $1::text, $2::date, v.dimension, v.name, 1
FROM (VALUES ('country', $3::text), ('device', $4::text), ('referrer', CASE
  WHEN $5::text IN ('direct', 'unknown')
    OR EXISTS (SELECT FROM daily_breakdown
               WHERE site_id = $1 AND day = $2 AND dimension = 'referrer' AND name = $5)
    OR (SELECT count(*) FROM daily_breakdown
        WHERE site_id = $1 AND day = $2 AND dimension = 'referrer'
          AND name NOT IN ('direct', 'unknown', 'other')) < 100
  THEN $5 ELSE 'other' END)) AS v (dimension, name)
ON CONFLICT (site_id, day, dimension, name) DO UPDATE SET total_views = b.total_views + 1`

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

// errNotCounted ends a visit's transaction without saving anything.
var errNotCounted = errors.New("visit not counted")

// RecordVisit adds one view, and one unique visitor if a new counting window started. A visit over the daily
// cap, or to a site that was paused, changes nothing and returns the current totals.
func (s *Store) RecordVisit(ctx context.Context, site visits.Site, visitor visits.Visitor) (Totals, error) {
	var totals Totals
	// Everything commits together, so a failure can never leave the numbers disagreeing. Every visit locks
	// its rows in the same order, so no two can each wait for the other.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var day time.Time
		err := tx.QueryRow(ctx, useView, visitor.NetworkHash, visits.ViewsPerDayName, visits.MaxViewsPerDay).Scan(&day)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotCounted
		}
		if err != nil {
			return fmt.Errorf("use %s: %w", visits.ViewsPerDayName, err)
		}
		newUnique, err := countVisitor(ctx, tx, site, visitor)
		if err != nil {
			return err
		}

		// All visits to a site wait for its day and its row. Sending the rest together keeps that wait short.
		var batch pgx.Batch
		batch.Queue(addToDay, site.ID, day, newUnique)
		batch.Queue(addToLists, site.ID, day, visitor.Country, visitor.Device, visitor.Referrer)
		batch.Queue(addToSite, site.ID, newUnique).QueryRow(func(row pgx.Row) error {
			err := row.Scan(&totals.TotalViews, &totals.UniqueVisitors, &totals.RefreshSeconds, &totals.WindowMinutes)
			if errors.Is(err, pgx.ErrNoRows) {
				return errNotCounted
			}
			return err
		})
		// Last, because it locks rows of other addresses, whose requests must not wait for this site.
		batch.Queue(removeExpiredWindows)
		batch.Queue(removeExpiredLimits)
		if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
			return fmt.Errorf("add to totals: %w", err)
		}
		return nil
	})
	if errors.Is(err, errNotCounted) {
		// Not inside the transaction: a visit that needs two connections could wait for itself.
		return s.SiteTotals(ctx, site.ID)
	}
	if err != nil {
		return Totals{}, fmt.Errorf("record visit: %w", err)
	}
	return totals, nil
}

// countVisitor returns 1 if the visitor is new in this counting window and the address may still add one.
func countVisitor(ctx context.Context, tx pgx.Tx, site visits.Site, visitor visits.Visitor) (int64, error) {
	claim, err := tx.Exec(ctx, claimWindow, site.ID, visitor.Hash, site.WindowMinutes)
	if isForeignKeyError(err) {
		return 0, visits.ErrUnknownSite
	}
	if err != nil {
		return 0, fmt.Errorf("claim window: %w", err)
	}
	if claim.RowsAffected() == 0 {
		return 0, nil
	}
	allowed, err := useUnitOn(ctx, tx, visits.NewVisitorsPerWindow(site.WindowMinutes), visitor.NetworkHash)
	if err != nil {
		return 0, err
	}
	if allowed {
		return 1, nil
	}
	// A window starts only when a visitor is counted, so this one can still count as soon as there is room.
	if _, err := tx.Exec(ctx, giveUpWindow, site.ID, visitor.Hash); err != nil {
		return 0, fmt.Errorf("give up window: %w", err)
	}
	return 0, nil
}

// VerifiedSites lists the sites whose owner is verified. Only those that are not paused accept visits.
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
	return s.addSite(ctx, `
		INSERT INTO sites (site_id, origin, refresh_seconds, window_minutes, analytics_public, state, own_site)
		VALUES ($1, $2, $3, $4, $5, 'active', true)`,
		id, origin, settings.RefreshSeconds, settings.WindowMinutes, settings.AnalyticsPublic)
}

// AddPendingSite creates a site that counts nothing until its owner has published the code.
func (s *Store) AddPendingSite(ctx context.Context, id, origin string, settings visits.Settings, codeHash []byte) error {
	return s.addSite(ctx, `
		INSERT INTO sites (site_id, origin, refresh_seconds, window_minutes, analytics_public, state, verify_code_hash, verify_code_created_at)
		VALUES ($1, $2, $3, $4, $5, 'pending', $6, now())`,
		id, origin, settings.RefreshSeconds, settings.WindowMinutes, settings.AnalyticsPublic, codeHash)
}

func (s *Store) addSite(ctx context.Context, insert string, args ...any) error {
	_, err := s.pool.Exec(ctx, insert, args...)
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
