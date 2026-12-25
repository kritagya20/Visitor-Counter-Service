package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// ChangeSettings replaces only the given settings, and returns all of them.
func (s *Store) ChangeSettings(ctx context.Context, siteID string, change visits.SettingsChange) (visits.Settings, error) {
	var settings visits.Settings
	err := s.pool.QueryRow(ctx, `
		UPDATE sites
		SET refresh_seconds = coalesce($2, refresh_seconds),
		    window_minutes = coalesce($3, window_minutes),
		    analytics_public = coalesce($4, analytics_public)
		WHERE site_id = $1
		RETURNING refresh_seconds, window_minutes, analytics_public`,
		siteID, change.RefreshSeconds, change.WindowMinutes, change.AnalyticsPublic).
		Scan(&settings.RefreshSeconds, &settings.WindowMinutes, &settings.AnalyticsPublic)
	if errors.Is(err, pgx.ErrNoRows) {
		return visits.Settings{}, visits.ErrUnknownSite
	}
	if err != nil {
		return visits.Settings{}, fmt.Errorf("change settings: %w", err)
	}
	return settings, nil
}

// PauseSite stops counting for an active site. Once it returns, no visit counts, because each visit checks the
// state in its last step.
func (s *Store) PauseSite(ctx context.Context, siteID string) error {
	return s.changeState(ctx, siteID, "active", "paused")
}

// ResumeSite lets a paused site count again.
func (s *Store) ResumeSite(ctx context.Context, siteID string) error {
	return s.changeState(ctx, siteID, "paused", "active")
}

// changeState changes only a site that is in the expected state. Otherwise pausing and resuming a pending
// site would activate it without an ownership check.
func (s *Store) changeState(ctx context.Context, siteID, from, to string) error {
	changed, err := s.pool.Exec(ctx, `UPDATE sites SET state = $3 WHERE site_id = $1 AND state = $2`, siteID, from, to)
	if err != nil {
		return fmt.Errorf("change state: %w", err)
	}
	if changed.RowsAffected() == 1 {
		return nil
	}
	var state string
	err = s.pool.QueryRow(ctx, `SELECT state FROM sites WHERE site_id = $1`, siteID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return visits.ErrUnknownSite
	}
	if err != nil {
		return fmt.Errorf("read state: %w", err)
	}
	return fmt.Errorf("the site is %s, not %s", state, from)
}

// removeAttempts is enough, because a paused site gets no new visits that could be in the way.
const removeAttempts = 3

// RemoveSite deletes a site, and with it all its counts and keys. An active site stops counting first and stays
// paused if the deletion fails.
func (s *Store) RemoveSite(ctx context.Context, siteID string) error {
	if _, err := s.pool.Exec(ctx, `UPDATE sites SET state = 'paused' WHERE site_id = $1 AND state = 'active'`, siteID); err != nil {
		return fmt.Errorf("pause site: %w", err)
	}
	for attempt := 1; ; attempt++ {
		removed, err := s.pool.Exec(ctx, `DELETE FROM sites WHERE site_id = $1`, siteID)
		// A visit locks the day before the site, and a deletion the other way round. PostgreSQL then stops one.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "40P01" && attempt < removeAttempts {
			continue
		}
		if err != nil {
			return fmt.Errorf("the site no longer counts, but was perhaps not removed: %w", err)
		}
		if removed.RowsAffected() == 0 {
			return visits.ErrUnknownSite
		}
		return nil
	}
}
