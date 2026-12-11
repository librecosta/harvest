-- +goose Up
LOCK TABLE harvest_v2.product_sources IN ACCESS EXCLUSIVE MODE;

-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS (
  SELECT 1
  FROM harvest_v2.product_sources
  WHERE revoked_at IS NULL
  GROUP BY product_key, provider
  HAVING count(*) > 1
 ) THEN
  RAISE EXCEPTION 'Resolve duplicate active Harvest product and provider registrations before the identity migration';
 END IF;
END
$$;
-- +goose StatementEnd

CREATE TABLE harvest_v2.product_source_region_history AS
 SELECT id AS product_source_id, product_key, provider, region
 FROM harvest_v2.product_sources;
ALTER TABLE harvest_v2.product_source_region_history ADD PRIMARY KEY (product_source_id);

DROP INDEX harvest_v2.product_sources_current_identity_idx;
ALTER TABLE harvest_v2.product_sources DROP COLUMN region;
CREATE UNIQUE INDEX product_sources_current_identity_idx
 ON harvest_v2.product_sources(product_key, provider) WHERE revoked_at IS NULL;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Restore a verified backup to reverse the product identity migration'; END $$;
-- +goose StatementEnd
