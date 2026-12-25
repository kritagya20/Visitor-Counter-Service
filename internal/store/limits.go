package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// addUnit adds 1 to an address's count, or starts again from 1 when the period has ended. It changes no row
// when the limit is reached. PostgreSQL locks the row first, so two requests cannot both take the last unit.
const addUnit = `
ON CONFLICT (address_hash, limit_type) DO UPDATE
  SET used = CASE WHEN t.expires_at <= now() THEN 1 ELSE t.used + 1 END,
      expires_at = CASE WHEN t.expires_at <= now() THEN EXCLUDED.expires_at ELSE t.expires_at END
  WHERE t.expires_at <= now() OR t.used < $3`

// useUnit starts a period that lasts a number of seconds.
const useUnit = `
INSERT INTO traffic_limits AS t (address_hash, limit_type, used, expires_at)
VALUES ($1, $2, 1, now() + make_interval(secs => $4))` + addUnit

// useView uses one of the day's views, which end at midnight in India. It returns the day the unit belongs to.
// That can be the day after now(), which is the start of the transaction, if the visit waited past midnight.
const useView = `
INSERT INTO traffic_limits AS t (address_hash, limit_type, used, expires_at)
VALUES ($1, $2, 1, ((now() AT TIME ZONE 'Asia/Kolkata')::date + 1)::timestamp AT TIME ZONE 'Asia/Kolkata')` + addUnit + `
RETURNING (expires_at AT TIME ZONE 'Asia/Kolkata')::date - 1`

// removeExpiredLimits clears a small batch and skips rows that another request is using. It waits a minute,
// longer than any request lasts: a visit that began before midnight still needs the old day's row, or it would
// start that day again at 0.
const removeExpiredLimits = `
DELETE FROM traffic_limits
WHERE (address_hash, limit_type) IN (
  SELECT address_hash, limit_type FROM traffic_limits
  WHERE expires_at <= now() - interval '1 minute'
  ORDER BY expires_at
  LIMIT 100
  FOR UPDATE SKIP LOCKED)`

// UseUnit counts one request against a limit, and reports whether it is still allowed.
func (s *Store) UseUnit(ctx context.Context, limit visits.Limit, addressHash []byte) (allowed bool, err error) {
	return useUnitOn(ctx, s.pool, limit, addressHash)
}

// execer is what a connection pool and a transaction have in common.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func useUnitOn(ctx context.Context, db execer, limit visits.Limit, addressHash []byte) (allowed bool, err error) {
	changed, err := db.Exec(ctx, useUnit, addressHash, limit.Name, limit.Max, limit.Period.Seconds())
	if err != nil {
		return false, fmt.Errorf("use %s: %w", limit.Name, err)
	}
	return changed.RowsAffected() == 1, nil
}
