-- +goose Up
ALTER TABLE harvest_v2.collection_plans DROP CONSTRAINT collection_plans_kind,
    ADD CONSTRAINT collection_plans_kind CHECK (
        provider = 'steam' AND kind IN ('steam.details','steam.assets','steam.events','steam.players','steam.price')
        OR provider = 'web' AND kind IN ('web.http','web.dns','web.tls','web.rdap'));

CREATE TABLE harvest_v2.steam_event_progress (
    app_id text NOT NULL,
    language text NOT NULL,
    complete boolean NOT NULL DEFAULT false,
    head text NOT NULL DEFAULT '',
    checkpoint jsonb NOT NULL DEFAULT '{}',
    work_id uuid,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (app_id, language)
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Restore a verified backup to reverse Steam event and price coverage'; END $$;
-- +goose StatementEnd
