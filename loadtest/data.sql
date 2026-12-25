-- The site under test with a year of views, as if it had been busy every day.
INSERT INTO sites (site_id, origin, state) VALUES ('load-test', 'https://load-test.example', 'active');

INSERT INTO daily_totals (site_id, day, total_views, unique_visitors)
SELECT 'load-test', (now() AT TIME ZONE 'Asia/Kolkata')::date - n, 1010, 400
FROM generate_series(1, 364) AS n;

SELECT to_regclass('daily_breakdown') IS NOT NULL AS has_lists \gset
\if :has_lists
INSERT INTO daily_breakdown (site_id, day, dimension, name, total_views)
SELECT t.site_id, t.day, v.dimension, v.name, v.views
FROM daily_totals t
CROSS JOIN (
    SELECT 'country' AS dimension, unnest(ARRAY['IN', 'US', 'DE', 'GB', 'SG']) AS name, 202 AS views
    UNION ALL
    SELECT 'device', unnest(ARRAY['desktop', 'mobile']), 505
    UNION ALL
    SELECT 'referrer', 'old-' || n || '.example.com', 10 FROM generate_series(1, 100) AS n
    UNION ALL
    SELECT 'referrer', 'other', 10
) AS v;
\endif

UPDATE sites SET (total_views, unique_visitors) =
    (SELECT sum(total_views), sum(unique_visitors) FROM daily_totals);
ANALYZE;
