-- +goose Up
CREATE TABLE harvest_v2.collection_plans (
    id uuid PRIMARY KEY,
    provider text NOT NULL,
    kind text NOT NULL,
    enabled boolean NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    schedule jsonb NOT NULL,
    scopes jsonb NOT NULL,
    next_slot_at timestamptz NOT NULL,
    last_missed_at timestamptz,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (provider, kind),
    CHECK ((provider = 'steam' AND kind IN ('steam.details', 'steam.assets', 'steam.events', 'steam.players', 'steam.news'))
        OR (provider = 'web' AND kind IN ('web.http', 'web.dns', 'web.tls', 'web.robots', 'web.sitemap', 'web.rdap', 'web.assets'))),
    CHECK (jsonb_typeof(schedule) = 'object' AND jsonb_typeof(scopes) = 'array')
);
CREATE INDEX collection_plans_due ON harvest_v2.collection_plans (next_slot_at, id) WHERE enabled;

CREATE TABLE harvest_v2.collection_runs (
    id uuid PRIMARY KEY,
    plan_id uuid NOT NULL REFERENCES harvest_v2.collection_plans(id),
    provider text NOT NULL,
    kind text NOT NULL,
    plan_revision bigint NOT NULL,
    scopes jsonb NOT NULL,
    slot_at timestamptz,
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'preparing' CHECK (state IN ('preparing', 'running', 'finished')),
    result text CHECK (result IN ('completed', 'partial', 'failed', 'cancelled')),
    source_count bigint NOT NULL DEFAULT 0,
    work_count bigint NOT NULL DEFAULT 0,
    completed_count bigint NOT NULL DEFAULT 0,
    failed_count bigint NOT NULL DEFAULT 0,
    expired_count bigint NOT NULL DEFAULT 0,
    cancelled_count bigint NOT NULL DEFAULT 0,
    last_claim_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    prepared_at timestamptz,
    finished_at timestamptz,
    CHECK (window_start < window_end),
    CHECK ((state = 'finished') = (result IS NOT NULL AND finished_at IS NOT NULL)),
    UNIQUE (plan_id, slot_at)
);
CREATE UNIQUE INDEX collection_one_active_run ON harvest_v2.collection_runs (plan_id) WHERE state <> 'finished';
CREATE INDEX collection_running_runs ON harvest_v2.collection_runs (window_end, last_claim_at, id) WHERE state = 'running';

-- Membership is frozen, but each referenced registration remains subject to revocation.
CREATE TABLE harvest_v2.run_sources (
    run_id uuid NOT NULL REFERENCES harvest_v2.collection_runs(id) ON DELETE CASCADE,
    canonical_source_key text NOT NULL,
    product_source_id uuid NOT NULL REFERENCES harvest_v2.product_sources(id),
    PRIMARY KEY (run_id, canonical_source_key, product_source_id)
);

CREATE TABLE harvest_v2.run_items (
    id uuid PRIMARY KEY,
    run_id uuid NOT NULL REFERENCES harvest_v2.collection_runs(id) ON DELETE CASCADE,
    canonical_source_key text NOT NULL,
    scope_key text NOT NULL,
    scope jsonb NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'leased', 'completed', 'failed', 'cancelled', 'expired')),
    lease_id uuid,
    lease_owner text,
    lease_generation bigint NOT NULL DEFAULT 0 CHECK (lease_generation >= 0),
    lease_until timestamptz,
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at timestamptz,
    finished_at timestamptz,
    reason text,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    prior_success_at timestamptz,
    UNIQUE (run_id, canonical_source_key, scope_key),
    CHECK (jsonb_typeof(scope) = 'object'),
    CHECK (state <> 'leased' OR (lease_id IS NOT NULL AND lease_owner IS NOT NULL AND lease_until IS NOT NULL)),
    CHECK ((state IN ('completed', 'failed', 'cancelled', 'expired')) = (finished_at IS NOT NULL))
);
CREATE INDEX collection_claim_items ON harvest_v2.run_items (run_id, prior_success_at NULLS FIRST, available_at, id)
    WHERE state IN ('pending', 'leased');
CREATE INDEX collection_run_lease_expiry ON harvest_v2.run_items (run_id, lease_until) WHERE state = 'leased';
CREATE INDEX collection_success_history ON harvest_v2.run_items (canonical_source_key, scope_key, finished_at, run_id)
    WHERE state = 'completed';

-- +goose Down
DROP TABLE harvest_v2.run_items;
DROP TABLE harvest_v2.run_sources;
DROP TABLE harvest_v2.collection_runs;
DROP TABLE harvest_v2.collection_plans;
