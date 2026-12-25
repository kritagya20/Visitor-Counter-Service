package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// UnusualDay is a site that had far more views yesterday than in the week before.
type UnusualDay struct {
	SiteID  string
	Views   int64
	Average float64
}

// findUnusualDays compares yesterday, in India, with the average of the 7 days before it. A day without visits
// has no row and counts as 0, so the sum is always divided by 7.
const findUnusualDays = `
WITH today AS (SELECT (now() AT TIME ZONE 'Asia/Kolkata')::date AS day)
SELECT y.site_id, y.total_views, (coalesce(sum(r.total_views), 0) / 7.0)::float8
FROM today
JOIN daily_totals y ON y.day = today.day - 1
LEFT JOIN daily_totals r ON r.site_id = y.site_id AND r.day BETWEEN y.day - 7 AND y.day - 1
WHERE y.total_views > 200
GROUP BY y.site_id, y.total_views
HAVING y.total_views > 5 * coalesce(sum(r.total_views), 0) / 7.0
ORDER BY y.site_id`

// UnusualDays lists the sites with over 200 views yesterday that were also over 5 times their average.
func (s *Store) UnusualDays(ctx context.Context) ([]UnusualDay, error) {
	rows, err := s.pool.Query(ctx, findUnusualDays)
	if err != nil {
		return nil, fmt.Errorf("find unusual days: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowToStructByPos[UnusualDay])
	if err != nil {
		return nil, fmt.Errorf("read unusual days: %w", err)
	}
	return days, nil
}
