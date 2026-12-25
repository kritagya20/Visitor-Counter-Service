package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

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
