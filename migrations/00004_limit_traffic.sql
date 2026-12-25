-- +goose Up
-- No foreign key to sites: it would lock that table here, and every limit check would touch it.
CREATE TABLE traffic_limits (
    address_hash bytea NOT NULL,
    limit_type   text NOT NULL CHECK (limit_type IN ('visits_minute', 'reads_minute', 'views_day', 'uniques_window')),
    used         integer NOT NULL,
    expires_at   timestamptz NOT NULL,
    PRIMARY KEY (address_hash, limit_type)
);
CREATE INDEX traffic_limits_expires_at ON traffic_limits (expires_at);
GRANT SELECT, INSERT, UPDATE, DELETE ON traffic_limits TO counter_api;

-- +goose Down
-- Every limit check would queue behind this change while it waits for the table, so it gives up early instead.
SET LOCAL lock_timeout = '2s';
DROP TABLE traffic_limits;
