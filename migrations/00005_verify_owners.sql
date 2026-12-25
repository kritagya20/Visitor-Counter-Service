-- +goose Up
-- Every visit would queue behind this change while it waits for the table, so it gives up early instead.
SET LOCAL lock_timeout = '2s';
-- A site stays "not the operator's own" unless add-own-site says otherwise. Marking existing sites here would
-- let other people's sites skip the ownership check after this migration was undone and applied again.
ALTER TABLE sites
    ADD COLUMN own_site               boolean NOT NULL DEFAULT false,
    ADD COLUMN verify_code_hash       bytea,
    ADD COLUMN verify_code_created_at timestamptz,
    ADD CONSTRAINT sites_verify_code CHECK ((verify_code_hash IS NULL) = (verify_code_created_at IS NULL));

CREATE TABLE site_keys (
    key_hash     bytea PRIMARY KEY,
    site_id      text NOT NULL REFERENCES sites ON DELETE CASCADE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    cancelled_at timestamptz
);
CREATE UNIQUE INDEX site_keys_one_active ON site_keys (site_id) WHERE cancelled_at IS NULL;
GRANT SELECT ON site_keys TO counter_api;

-- +goose Down
SET LOCAL lock_timeout = '2s';
DROP TABLE site_keys;
ALTER TABLE sites
    DROP COLUMN verify_code_created_at,
    DROP COLUMN verify_code_hash,
    DROP COLUMN own_site;
