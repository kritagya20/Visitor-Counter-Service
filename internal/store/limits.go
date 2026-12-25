package store

import (
	"context"
	"fmt"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// useUnit adds 1 to an address's count, or starts again from 1 when the period has ended. It changes no row
// when the limit is reached. PostgreSQL locks the row first, so two requests cannot both take the last unit.
const useUnit = `
INSERT INTO traffic_limits AS t (address_hash, limit_type, used, expires_at)
VALUES ($1, $2, 1, now() + make_interval(secs => $4))
ON CONFLICT (address_hash, limit_type) DO UPDATE
  SET used = CASE WHEN t.expires_at <= now() THEN 1 ELSE t.used + 1 END,
      expires_at = CASE WHEN t.expires_at <= now() THEN EXCLUDED.expires_at ELSE t.expires_at END
  WHERE t.expires_at <= now() OR t.used < $3`

// UseUnit counts one request against a limit, and reports whether it is still allowed.
func (s *Store) UseUnit(ctx context.Context, limit visits.Limit, addressHash []byte) (allowed bool, err error) {
	changed, err := s.pool.Exec(ctx, useUnit, addressHash, limit.Name, limit.Max, limit.Period.Seconds())
	if err != nil {
		return false, fmt.Errorf("use %s: %w", limit.Name, err)
	}
	return changed.RowsAffected() == 1, nil
}
