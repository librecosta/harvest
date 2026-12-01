-- +goose Up
ALTER TABLE harvest_v2.collection_plans DROP CONSTRAINT collection_plans_check;
ALTER TABLE harvest_v2.collection_plans ADD CONSTRAINT collection_plans_kind CHECK (
    (provider = 'steam' AND kind IN ('steam.details', 'steam.assets', 'steam.events', 'steam.players', 'steam.news', 'steam.catalog'))
    OR (provider = 'web' AND kind IN ('web.http', 'web.dns', 'web.tls', 'web.robots', 'web.sitemap', 'web.rdap', 'web.assets'))
);

ALTER TABLE harvest_v2.run_items ADD COLUMN params jsonb CHECK (jsonb_typeof(params) = 'object');
ALTER TABLE harvest_v2.collection_runs ADD COLUMN catalog_continues boolean NOT NULL DEFAULT false;

CREATE TABLE harvest_v2.steam_catalog_progress (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    next_app_id bigint NOT NULL DEFAULT 0 CHECK (next_app_id BETWEEN 0 AND 4294967295)
);
INSERT INTO harvest_v2.steam_catalog_progress DEFAULT VALUES;

CREATE TABLE harvest_v2.steam_catalog_entries (
    app_id bigint PRIMARY KEY CHECK (app_id BETWEEN 1 AND 4294967295),
    name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 192),
    last_modified bigint NOT NULL CHECK (last_modified > 0),
    price_change_number numeric(20, 0) NOT NULL CHECK (price_change_number BETWEEN 0 AND 18446744073709551615),
    observed_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE harvest_v2.steam_catalog_entries;
DROP TABLE harvest_v2.steam_catalog_progress;
DELETE FROM harvest_v2.collection_runs WHERE kind = 'steam.catalog';
DELETE FROM harvest_v2.collection_plans WHERE kind = 'steam.catalog';
ALTER TABLE harvest_v2.collection_runs DROP COLUMN catalog_continues;
ALTER TABLE harvest_v2.run_items DROP COLUMN params;
ALTER TABLE harvest_v2.collection_plans DROP CONSTRAINT collection_plans_kind;
ALTER TABLE harvest_v2.collection_plans ADD CONSTRAINT collection_plans_check CHECK (
    (provider = 'steam' AND kind IN ('steam.details', 'steam.assets', 'steam.events', 'steam.players', 'steam.news'))
    OR (provider = 'web' AND kind IN ('web.http', 'web.dns', 'web.tls', 'web.robots', 'web.sitemap', 'web.rdap', 'web.assets'))
);
