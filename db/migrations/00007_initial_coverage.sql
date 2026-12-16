-- +goose Up
-- Keep the last admission per active member, even after its request history expires.
ALTER TABLE harvest_v2.source_members
    ADD COLUMN initial_version bigint NOT NULL DEFAULT 0,
    ADD COLUMN initial_contract text NOT NULL DEFAULT '',
    ADD COLUMN initial_request_id uuid;

-- +goose Down
ALTER TABLE harvest_v2.source_members
    DROP COLUMN initial_version, DROP COLUMN initial_contract, DROP COLUMN initial_request_id;
