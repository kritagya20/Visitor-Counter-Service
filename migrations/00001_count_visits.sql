-- +goose Up
CREATE TABLE sites (
    site_id          text PRIMARY KEY CHECK (site_id ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    origin           text NOT NULL,
    state            text NOT NULL CHECK (state IN ('pending', 'active', 'paused')),
    -- 0 turns automatic refresh off.
    refresh_seconds  integer NOT NULL DEFAULT 30 CHECK (refresh_seconds = 0 OR refresh_seconds BETWEEN 15 AND 300),
    window_minutes   integer NOT NULL DEFAULT 60 CHECK (window_minutes BETWEEN 15 AND 1440),
    analytics_public boolean NOT NULL DEFAULT false,
    total_views      bigint NOT NULL DEFAULT 0,
    unique_visitors  bigint NOT NULL DEFAULT 0,
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE daily_totals (
    site_id         text NOT NULL REFERENCES sites ON DELETE CASCADE,
    day             date NOT NULL,
    total_views     bigint NOT NULL DEFAULT 0,
    unique_visitors bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (site_id, day)
);

CREATE TABLE visitor_windows (
    site_id      text NOT NULL REFERENCES sites ON DELETE CASCADE,
    visitor_hash bytea NOT NULL,
    expires_at   timestamptz NOT NULL,
    PRIMARY KEY (site_id, visitor_hash)
);
CREATE INDEX visitor_windows_expires_at ON visitor_windows (expires_at);

-- The API's account. It cannot log in until the operator gives it a password.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'counter_api') THEN
        CREATE ROLE counter_api NOLOGIN;
    END IF;
END
$$;
-- +goose StatementEnd
ALTER ROLE counter_api SET lock_timeout = '3s';
GRANT SELECT, UPDATE (total_views, unique_visitors) ON sites TO counter_api;
GRANT SELECT, INSERT, UPDATE ON daily_totals TO counter_api;
GRANT SELECT, INSERT, UPDATE, DELETE ON visitor_windows TO counter_api;

-- +goose Down
-- The role stays, because it may own a password and other databases may use it.
DROP TABLE visitor_windows;
DROP TABLE daily_totals;
DROP TABLE sites;
