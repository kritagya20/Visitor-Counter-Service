package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// ErrCodeNotValid means the code was used, replaced or is too old.
var ErrCodeNotValid = errors.New("the code was already used, replaced or is over 7 days old; make another with new-code")

// ErrOwnSite means the site belongs to the operator, whose sites need no ownership check.
var ErrOwnSite = errors.New("this is your own site, which needs no code")

// ReplaceCode makes a new verification code valid and the old one useless, and returns the site's origin. The
// site's state stays.
func (s *Store) ReplaceCode(ctx context.Context, siteID string, codeHash []byte) (origin string, err error) {
	err = s.pool.QueryRow(ctx, `
		UPDATE sites SET verify_code_hash = $2, verify_code_created_at = now()
		WHERE site_id = $1 AND NOT own_site
		RETURNING origin`, siteID, codeHash).Scan(&origin)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM sites WHERE site_id = $1)`, siteID).Scan(&exists); err != nil {
			return "", fmt.Errorf("read site: %w", err)
		}
		if exists {
			return "", ErrOwnSite
		}
		return "", visits.ErrUnknownSite
	}
	if err != nil {
		return "", fmt.Errorf("replace code: %w", err)
	}
	return origin, nil
}

// codeIsValid ends a code after exactly 7 days. A day can have 23 hours where clocks change, so it counts hours.
const codeIsValid = `verify_code_created_at > now() - interval '168 hours'`

// Ownership is what is known about a site before its owner is checked.
type Ownership struct {
	Origin   string
	State    string
	Own      bool   // the operator's own site
	CodeHash []byte // nil when there is no code that can still be used
}

// SiteOwnership reads a site in any state.
func (s *Store) SiteOwnership(ctx context.Context, siteID string) (Ownership, error) {
	var site Ownership
	err := s.pool.QueryRow(ctx, `
		SELECT origin, state, own_site, CASE WHEN `+codeIsValid+` THEN verify_code_hash END
		FROM sites WHERE site_id = $1`, siteID).Scan(&site.Origin, &site.State, &site.Own, &site.CodeHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return Ownership{}, visits.ErrUnknownSite
	}
	if err != nil {
		return Ownership{}, fmt.Errorf("read site: %w", err)
	}
	return site, nil
}

// ActivateSite lets a pending site count. It checks the code once more, because it can run out or be replaced
// while the site is asked for it.
func (s *Store) ActivateSite(ctx context.Context, siteID string, codeHash []byte) error {
	changed, err := s.pool.Exec(ctx, `
		UPDATE sites SET state = 'active'
		WHERE site_id = $1 AND state = 'pending' AND verify_code_hash = $2 AND `+codeIsValid, siteID, codeHash)
	if err != nil {
		return fmt.Errorf("activate site: %w", err)
	}
	if changed.RowsAffected() == 0 {
		return ErrCodeNotValid
	}
	return nil
}
