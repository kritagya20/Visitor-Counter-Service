-- +goose Up
-- Every visit would queue behind this change while it waits for the table, so it gives up early instead.
SET LOCAL lock_timeout = '2s';
-- Kept apart from the counted totals. counter_api can read these columns, but its right to update names others.
ALTER TABLE sites
    ADD COLUMN starting_views   bigint NOT NULL DEFAULT 0 CHECK (starting_views BETWEEN 0 AND 1000000000),
    ADD COLUMN starting_uniques bigint NOT NULL DEFAULT 0 CHECK (starting_uniques BETWEEN 0 AND 1000000000),
    ADD CONSTRAINT sites_starting_uniques_within_views CHECK (starting_uniques <= starting_views);

-- +goose Down
SET LOCAL lock_timeout = '2s';
ALTER TABLE sites
    DROP COLUMN starting_uniques,
    DROP COLUMN starting_views;
