-- +goose Up
CREATE TABLE harvest_v2.network_workers (
    id text PRIMARY KEY,
    max_slots integer NOT NULL CHECK (max_slots BETWEEN 1 AND 64),
    enabled boolean NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    boot_id uuid,
    online_until timestamptz,
    advertisements jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(advertisements) = 'array'),
    CHECK ((boot_id IS NULL) = (online_until IS NULL))
);

CREATE TABLE harvest_v2.network_nodes (
    id uuid PRIMARY KEY,
    worker_id text NOT NULL REFERENCES harvest_v2.network_workers(id),
    profile text NOT NULL,
    path_id text NOT NULL,
    region text NOT NULL,
    egress_group text NOT NULL,
    enabled boolean NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    UNIQUE (worker_id, profile, path_id)
);
CREATE INDEX network_nodes_by_worker ON harvest_v2.network_nodes (worker_id, egress_group, id) WHERE enabled;

CREATE TABLE harvest_v2.network_accounts (
    id text PRIMARY KEY,
    window_seconds integer NOT NULL,
    requests integer NOT NULL,
    daily_limit integer NOT NULL CHECK (daily_limit >= 0),
    enabled boolean NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    cooldown_until timestamptz,
    CHECK ((window_seconds = 0 AND requests = 0) OR (window_seconds BETWEEN 1 AND 86400 AND requests > 0)),
    CHECK (requests > 0 OR daily_limit > 0)
);

CREATE TABLE harvest_v2.network_policies (
    egress_group text NOT NULL,
    class text NOT NULL CHECK (class IN ('steam_storefront', 'steam_web_api', 'web_http', 'dns_resolver', 'rdap')),
    window_seconds integer NOT NULL CHECK (window_seconds BETWEEN 1 AND 86400),
    requests integer NOT NULL CHECK (requests > 0),
    burst integer NOT NULL CHECK (burst BETWEEN 1 AND requests),
    concurrency integer NOT NULL CHECK (concurrency BETWEEN 1 AND 64),
    timeout_seconds integer NOT NULL CHECK (timeout_seconds BETWEEN 1 AND 120),
    max_attempts integer NOT NULL CHECK (max_attempts BETWEEN 1 AND 5),
    retry_seconds integer NOT NULL CHECK (retry_seconds BETWEEN 0 AND 300),
    cooldown_seconds integer NOT NULL CHECK (cooldown_seconds BETWEEN 1 AND 86400),
    account_id text REFERENCES harvest_v2.network_accounts(id),
    enabled boolean NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    cooldown_until timestamptz,
    PRIMARY KEY (egress_group, class)
);

CREATE TABLE harvest_v2.network_group_leases (
    egress_group text PRIMARY KEY,
    worker_id text NOT NULL REFERENCES harvest_v2.network_workers(id),
    boot_id uuid NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE TABLE harvest_v2.network_grants (
    id uuid PRIMARY KEY,
    work_id uuid NOT NULL REFERENCES harvest_v2.run_items(id) ON DELETE CASCADE,
    lease_id uuid NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    worker_id text NOT NULL REFERENCES harvest_v2.network_workers(id),
    boot_id uuid NOT NULL,
    node_id uuid NOT NULL REFERENCES harvest_v2.network_nodes(id),
    region text NOT NULL,
    egress_group text NOT NULL,
    class text NOT NULL,
    account_id text REFERENCES harvest_v2.network_accounts(id),
    requests integer NOT NULL CHECK (requests BETWEEN 1 AND 128),
    slots integer NOT NULL CHECK (slots BETWEEN 1 AND 64),
    policy jsonb NOT NULL CHECK (jsonb_typeof(policy) = 'object'),
    advertisement jsonb NOT NULL CHECK (jsonb_typeof(advertisement) = 'object'),
    reserved_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    settled_at timestamptz,
    used integer,
    unused integer,
    retry_after_seconds integer,
    latency_millis bigint,
    CHECK (expires_at > reserved_at),
    CHECK ((settled_at IS NULL AND used IS NULL AND unused IS NULL AND retry_after_seconds IS NULL AND latency_millis IS NULL)
        OR (settled_at IS NOT NULL AND used IS NOT NULL AND unused IS NOT NULL AND retry_after_seconds IS NOT NULL
           AND latency_millis IS NOT NULL AND latency_millis BETWEEN 0 AND used * 120000::bigint
           AND used >= 0 AND unused >= 0 AND used + unused <= requests AND retry_after_seconds >= 0)),
    UNIQUE (work_id, generation),
    FOREIGN KEY (egress_group, class) REFERENCES harvest_v2.network_policies (egress_group, class)
);
CREATE INDEX network_grants_egress_window ON harvest_v2.network_grants (egress_group, class, expires_at);
CREATE INDEX network_grants_account_window ON harvest_v2.network_grants (account_id, expires_at) WHERE account_id IS NOT NULL;
CREATE INDEX network_grants_worker_active ON harvest_v2.network_grants (worker_id, expires_at) WHERE settled_at IS NULL;
CREATE INDEX network_grants_node_active ON harvest_v2.network_grants (node_id, expires_at) WHERE settled_at IS NULL;
CREATE INDEX network_grants_recent ON harvest_v2.network_grants (egress_group, class, settled_at) WHERE latency_millis > 0;
CREATE INDEX network_grants_prune ON harvest_v2.network_grants (expires_at, id);

-- +goose Down
DROP TABLE harvest_v2.network_grants;
DROP TABLE harvest_v2.network_group_leases;
DROP TABLE harvest_v2.network_policies;
DROP TABLE harvest_v2.network_accounts;
DROP TABLE harvest_v2.network_nodes;
DROP TABLE harvest_v2.network_workers;
