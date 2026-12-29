-- +goose Up
-- Pre-migration cursors older than the current inventory still need a full rebuild.
ALTER TABLE harvest_v2.product_sources ADD COLUMN last_removal_version bigint NOT NULL DEFAULT 0;
UPDATE harvest_v2.product_sources SET last_removal_version = member_version;
ALTER TABLE harvest_v2.source_members ADD COLUMN added_version bigint NOT NULL DEFAULT 0;
ALTER TABLE harvest_v2.run_items ADD COLUMN result_position bigint;

-- +goose Down
ALTER TABLE harvest_v2.run_items DROP COLUMN result_position;
ALTER TABLE harvest_v2.source_members DROP COLUMN added_version;
ALTER TABLE harvest_v2.product_sources DROP COLUMN last_removal_version;
