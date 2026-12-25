package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kritagya20/Visitor-Counter-Service/internal/visits"
)

// Day is what a site counted on one day in India.
type Day struct {
	Day            time.Time
	TotalViews     int64
	UniqueVisitors int64
}

// NamedViews is one line of a list, such as a country with its views.
type NamedViews struct {
	Name       string
	TotalViews int64
}

// Stats are a site's analytics for a range of days. Every list adds up to the views of the days.
type Stats struct {
	Days      []Day // every day of the range, in order
	Countries []NamedViews
	Devices   []NamedViews
	Referrers []NamedViews
}

// ReadAccess says whether a key may read a site's analytics. A public site needs none. It is asked for every
// request, because a cancelled key or a change to private must work at once.
func (s *Store) ReadAccess(ctx context.Context, siteID string, keyHash []byte) (public, allowed bool, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT analytics_public, analytics_public OR EXISTS (
		  SELECT FROM site_keys WHERE site_id = $1 AND key_hash = $2 AND cancelled_at IS NULL)
		FROM sites WHERE site_id = $1 AND state <> 'pending'`, siteID, keyHash).Scan(&public, &allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, visits.ErrUnknownSite
	}
	if err != nil {
		return false, false, fmt.Errorf("check access: %w", err)
	}
	return public, allowed, nil
}

// readStats reads the days and the lists in one statement, which sees one moment. In two, a visit between them
// would make them disagree. Only finished days count: watching today's numbers would show single visits.
const readStats = `
WITH today AS (
  SELECT (now() AT TIME ZONE 'Asia/Kolkata')::date AS today
), span AS (
  SELECT coalesce($2::date, today - 30) AS first, coalesce($3::date, today - 1) AS last, today FROM today
), sums AS (
  SELECT dimension, name, sum(total_views) AS views
  FROM span JOIN daily_breakdown ON day BETWEEN first AND last AND day < today
  WHERE site_id = $1
  GROUP BY dimension, name
), labelled AS (
  -- Few views could point to one person. At most 19 referrers keep their name, and the rest become one more.
  SELECT dimension, views,
         CASE WHEN views < 5 OR (dimension = 'referrer' AND row_number() OVER (
                PARTITION BY dimension ORDER BY name = 'other', views DESC, name COLLATE "C") > 19)
              THEN 'other' ELSE name END AS name
  FROM sums
), lists AS (
  SELECT dimension, name, sum(views)::bigint AS views FROM labelled GROUP BY dimension, name
), days AS (
  SELECT d::date AS day, coalesce(total_views, 0) AS views, coalesce(unique_visitors, 0) AS uniques
  FROM span CROSS JOIN generate_series(first::timestamp, last::timestamp, interval '1 day') AS d
  LEFT JOIN daily_totals ON site_id = $1 AND daily_totals.day = d::date AND daily_totals.day < today
)
SELECT * FROM (
  SELECT 'day' AS dimension, day, '' AS name, views, uniques FROM days
  UNION ALL
  SELECT dimension, NULL, name, views, 0 FROM lists) AS answer
ORDER BY dimension, day, name = 'other', views DESC, name`

// Stats reads a site's analytics for a range of days, both ends included. Without dates, these are the 30 days
// that ended yesterday. It never includes starting counts, which belong to no day.
func (s *Store) Stats(ctx context.Context, siteID string, from, to *time.Time) (Stats, error) {
	var stats Stats
	lists := map[string]*[]NamedViews{"country": &stats.Countries, "device": &stats.Devices, "referrer": &stats.Referrers}
	rows, _ := s.pool.Query(ctx, readStats, siteID, from, to) // ForEachRow returns the error
	var dimension, name string
	var day *time.Time
	var views, uniques int64
	_, err := pgx.ForEachRow(rows, []any{&dimension, &day, &name, &views, &uniques}, func() error {
		if day != nil {
			stats.Days = append(stats.Days, Day{*day, views, uniques})
			return nil
		}
		list := lists[dimension]
		*list = append(*list, NamedViews{name, views})
		return nil
	})
	if err != nil {
		return Stats{}, fmt.Errorf("read stats: %w", err)
	}
	return stats, nil
}
