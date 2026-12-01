-- +goose Up
CREATE SCHEMA harvest_v2;

CREATE TABLE harvest_v2.product_sources (
    id uuid PRIMARY KEY,
    product_key text NOT NULL CHECK (product_key ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    region text NOT NULL CHECK (region IN ('cn', 'intl')),
    provider text NOT NULL CHECK (provider IN ('steam', 'web')),
    endpoint text NOT NULL CHECK (octet_length(endpoint) BETWEEN 1 AND 2048),
    credential_ref text NOT NULL CHECK (credential_ref ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    enabled boolean NOT NULL,
    revoked_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    member_version bigint NOT NULL DEFAULT 0 CHECK (member_version >= 0),
    member_count integer NOT NULL DEFAULT 0 CHECK (member_count >= 0),
    last_success_at timestamptz,
    last_sync_at timestamptz,
    last_sync_result text NOT NULL DEFAULT 'never' CHECK (last_sync_result IN (
        'never', 'ok', 'credential_unavailable', 'request_failed', 'invalid_snapshot', 'invalid_member', 'snapshot_too_large'
    )),
    sync_version bigint NOT NULL DEFAULT 0 CHECK (sync_version >= 0),
    CHECK (revoked_at IS NULL OR NOT enabled)
);

CREATE UNIQUE INDEX product_sources_current_identity_idx ON harvest_v2.product_sources (product_key, region, provider)
    WHERE revoked_at IS NULL;
CREATE INDEX product_sources_active_provider_idx ON harvest_v2.product_sources (provider, id)
    WHERE enabled AND revoked_at IS NULL;

CREATE TABLE harvest_v2.source_members (
    product_source_id uuid NOT NULL REFERENCES harvest_v2.product_sources (id),
    canonical_source_key text NOT NULL CHECK (octet_length(canonical_source_key) BETWEEN 1 AND 1024),
    PRIMARY KEY (product_source_id, canonical_source_key)
);
CREATE INDEX source_members_key_idx ON harvest_v2.source_members (canonical_source_key, product_source_id);

-- +goose Down
DROP TABLE harvest_v2.source_members;
DROP TABLE harvest_v2.product_sources;
DROP SCHEMA harvest_v2;
