package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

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
