-- +goose Up
-- Every visit would queue behind this change while it waits for a table, so it gives up early instead.
SET LOCAL lock_timeout = '2s';
-- Visits use traffic_limits before sites. The new table below locks sites, so this order avoids a deadlock.
ALTER TABLE traffic_limits
    DROP CONSTRAINT traffic_limits_limit_type_check,
    ADD CONSTRAINT traffic_limits_limit_type_check
        CHECK (limit_type IN ('visits_minute', 'reads_minute', 'views_day', 'uniques_window', 'stats_minute'));

CREATE TABLE daily_breakdown (
    site_id     text NOT NULL REFERENCES sites ON DELETE CASCADE,
    day         date NOT NULL,
    dimension   text NOT NULL CHECK (dimension IN ('country', 'device', 'referrer')),
    name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 253),
    total_views bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (site_id, day, dimension, name)
);
GRANT SELECT, INSERT, UPDATE ON daily_breakdown TO counter_api;

-- +goose Down
SET LOCAL lock_timeout = '2s';
ALTER TABLE traffic_limits DROP CONSTRAINT traffic_limits_limit_type_check;
DELETE FROM traffic_limits WHERE limit_type = 'stats_minute';
ALTER TABLE traffic_limits
    ADD CONSTRAINT traffic_limits_limit_type_check
        CHECK (limit_type IN ('visits_minute', 'reads_minute', 'views_day', 'uniques_window'));
DROP TABLE daily_breakdown;
