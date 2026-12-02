-- +goose Up
CREATE SCHEMA harvest_v2;

CREATE TABLE harvest_v2.collection_plans (
    id uuid NOT NULL,
    provider text NOT NULL,
    kind text NOT NULL,
    enabled boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    schedule jsonb NOT NULL,
    scopes jsonb NOT NULL,
    next_slot_at timestamptz NOT NULL,
    last_missed_at timestamptz,
    updated_at timestamptz DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT collection_plans_check1 CHECK (((jsonb_typeof(schedule) = 'object'::text) AND (jsonb_typeof(scopes) = 'array'::text))),
    CONSTRAINT collection_plans_kind CHECK ((((provider = 'steam'::text) AND (kind = ANY (ARRAY['steam.details'::text, 'steam.assets'::text, 'steam.events'::text, 'steam.players'::text]))) OR ((provider = 'web'::text) AND (kind = ANY (ARRAY['web.http'::text, 'web.dns'::text, 'web.tls'::text, 'web.rdap'::text]))))),
    CONSTRAINT collection_plans_revision_check CHECK ((revision > 0))
);

CREATE TABLE harvest_v2.collection_request_runs (
    request_id uuid NOT NULL,
    run_id uuid NOT NULL
);

CREATE TABLE harvest_v2.collection_requests (
    id uuid NOT NULL,
    product_source_id uuid NOT NULL,
    execution text NOT NULL,
    created_at timestamptz DEFAULT clock_timestamp() NOT NULL,
    expires_at timestamptz NOT NULL,
    CONSTRAINT collection_requests_execution_check CHECK ((execution = ANY (ARRAY['manual'::text, 'prefill'::text])))
);

CREATE TABLE harvest_v2.collection_runs (
    id uuid NOT NULL,
    plan_id uuid,
    provider text NOT NULL,
    kind text NOT NULL,
    plan_revision bigint,
    scopes jsonb NOT NULL,
    slot_at timestamptz,
    window_start timestamptz NOT NULL,
    window_end timestamptz NOT NULL,
    state text DEFAULT 'preparing'::text NOT NULL,
    result text,
    source_count bigint DEFAULT 0 NOT NULL,
    work_count bigint DEFAULT 0 NOT NULL,
    completed_count bigint DEFAULT 0 NOT NULL,
    failed_count bigint DEFAULT 0 NOT NULL,
    expired_count bigint DEFAULT 0 NOT NULL,
    cancelled_count bigint DEFAULT 0 NOT NULL,
    last_claim_at timestamptz,
    created_at timestamptz DEFAULT clock_timestamp() NOT NULL,
    prepared_at timestamptz,
    finished_at timestamptz,
    partial_count bigint DEFAULT 0 NOT NULL,
    execution text DEFAULT 'scheduled'::text NOT NULL,
    CONSTRAINT collection_runs_check CHECK ((window_start < window_end)),
    CONSTRAINT collection_runs_check1 CHECK (((state = 'finished'::text) = ((result IS NOT NULL) AND (finished_at IS NOT NULL)))),
    CONSTRAINT collection_runs_execution CHECK ((((execution = 'scheduled'::text) AND (plan_id IS NOT NULL)) OR (execution = ANY (ARRAY['manual'::text, 'prefill'::text])))),
    CONSTRAINT collection_runs_partial_count_check CHECK ((partial_count >= 0)),
    CONSTRAINT collection_runs_result_check CHECK ((result = ANY (ARRAY['completed'::text, 'partial'::text, 'failed'::text, 'cancelled'::text]))),
    CONSTRAINT collection_runs_state_check CHECK ((state = ANY (ARRAY['preparing'::text, 'running'::text, 'finished'::text])))
);

CREATE TABLE harvest_v2.current_results (
    provider text NOT NULL,
    source_key text NOT NULL,
    section text NOT NULL,
    condition_key text NOT NULL,
    content_hash text NOT NULL,
    observed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    egress_region text NOT NULL,
    "position" bigint NOT NULL,
    egress_group text DEFAULT ''::text NOT NULL,
    CONSTRAINT current_results_position_check CHECK (("position" > 0))
);

CREATE TABLE harvest_v2.network_accounts (
    id text NOT NULL,
    window_seconds integer NOT NULL,
    requests integer NOT NULL,
    daily_limit integer NOT NULL,
    enabled boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    cooldown_until timestamptz,
    CONSTRAINT network_accounts_check CHECK ((((window_seconds = 0) AND (requests = 0)) OR ((window_seconds >= 1) AND (window_seconds <= 86400) AND (requests > 0)))),
    CONSTRAINT network_accounts_check1 CHECK (((requests > 0) OR (daily_limit > 0))),
    CONSTRAINT network_accounts_daily_limit_check CHECK ((daily_limit >= 0)),
    CONSTRAINT network_accounts_revision_check CHECK ((revision > 0))
);

CREATE TABLE harvest_v2.network_grants (
    id uuid NOT NULL,
    work_id uuid NOT NULL,
    lease_id uuid NOT NULL,
    generation bigint NOT NULL,
    worker_id text NOT NULL,
    boot_id uuid NOT NULL,
    node_id uuid NOT NULL,
    region text NOT NULL,
    egress_group text NOT NULL,
    class text NOT NULL,
    account_id text,
    requests integer NOT NULL,
    slots integer NOT NULL,
    policy jsonb NOT NULL,
    advertisement jsonb NOT NULL,
    reserved_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    settled_at timestamptz,
    used integer,
    unused integer,
    retry_after_seconds integer,
    latency_millis bigint,
    egress_set text DEFAULT ''::text NOT NULL,
    failure_stage text DEFAULT ''::text NOT NULL,
    result_code text DEFAULT ''::text NOT NULL,
    reassigned boolean DEFAULT false NOT NULL,
    request_until timestamptz,
    diagnostics jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT network_grant_request_deadline CHECK (((request_until IS NULL) OR ((request_until >= reserved_at) AND (request_until <= expires_at)))),
    CONSTRAINT network_grants_advertisement_check CHECK ((jsonb_typeof(advertisement) = 'object'::text)),
    CONSTRAINT network_grants_check CHECK ((expires_at > reserved_at)),
    CONSTRAINT network_grants_check1 CHECK ((((settled_at IS NULL) AND (used IS NULL) AND (unused IS NULL) AND (retry_after_seconds IS NULL) AND (latency_millis IS NULL)) OR ((settled_at IS NOT NULL) AND (used IS NOT NULL) AND (unused IS NOT NULL) AND (retry_after_seconds IS NOT NULL) AND (latency_millis IS NOT NULL) AND ((latency_millis >= 0) AND (latency_millis <= (used * (120000)::bigint))) AND (used >= 0) AND (unused >= 0) AND ((used + unused) <= requests) AND (retry_after_seconds >= 0)))),
    CONSTRAINT network_grants_diagnostics_check CHECK ((jsonb_typeof(diagnostics) = 'object'::text)),
    CONSTRAINT network_grants_generation_check CHECK ((generation > 0)),
    CONSTRAINT network_grants_policy_check CHECK ((jsonb_typeof(policy) = 'object'::text)),
    CONSTRAINT network_grants_requests_check CHECK (((requests >= 1) AND (requests <= 128))),
    CONSTRAINT network_grants_slots_check CHECK (((slots >= 1) AND (slots <= 64)))
);

CREATE TABLE harvest_v2.network_group_leases (
    egress_group text NOT NULL,
    worker_id text NOT NULL,
    boot_id uuid NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE TABLE harvest_v2.network_nodes (
    id uuid NOT NULL,
    worker_id text NOT NULL,
    profile text NOT NULL,
    path_id text NOT NULL,
    region text NOT NULL,
    egress_group text NOT NULL,
    enabled boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    egress_set text DEFAULT ''::text NOT NULL,
    CONSTRAINT network_nodes_check CHECK (((egress_set = ''::text) OR ((egress_set = 'CN'::text) AND (upper(region) = 'CN'::text)) OR ((egress_set = 'INTL'::text) AND (upper(region) <> ALL (ARRAY['CN'::text, 'INTL'::text, 'AUTO'::text]))))),
    CONSTRAINT network_nodes_revision_check CHECK ((revision > 0))
);

CREATE TABLE harvest_v2.network_policies (
    egress_group text NOT NULL,
    class text NOT NULL,
    window_seconds integer NOT NULL,
    requests integer NOT NULL,
    burst integer NOT NULL,
    concurrency integer NOT NULL,
    timeout_seconds integer NOT NULL,
    max_attempts integer NOT NULL,
    retry_seconds integer NOT NULL,
    cooldown_seconds integer NOT NULL,
    account_id text,
    enabled boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    cooldown_until timestamptz,
    CONSTRAINT network_policies_check CHECK (((burst >= 1) AND (burst <= requests))),
    CONSTRAINT network_policies_class_check CHECK ((class = ANY (ARRAY['steam_storefront'::text, 'steam_web_api'::text, 'web_http'::text, 'dns_resolver'::text, 'rdap'::text]))),
    CONSTRAINT network_policies_concurrency_check CHECK (((concurrency >= 1) AND (concurrency <= 64))),
    CONSTRAINT network_policies_cooldown_seconds_check CHECK (((cooldown_seconds >= 1) AND (cooldown_seconds <= 86400))),
    CONSTRAINT network_policies_max_attempts_check CHECK (((max_attempts >= 1) AND (max_attempts <= 5))),
    CONSTRAINT network_policies_requests_check CHECK ((requests > 0)),
    CONSTRAINT network_policies_retry_seconds_check CHECK (((retry_seconds >= 0) AND (retry_seconds <= 300))),
    CONSTRAINT network_policies_revision_check CHECK ((revision > 0)),
    CONSTRAINT network_policies_timeout_seconds_check CHECK (((timeout_seconds >= 1) AND (timeout_seconds <= 120))),
    CONSTRAINT network_policies_window_seconds_check CHECK (((window_seconds >= 1) AND (window_seconds <= 86400)))
);

CREATE TABLE harvest_v2.network_workers (
    id text NOT NULL,
    max_slots integer NOT NULL,
    enabled boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    boot_id uuid,
    online_until timestamptz,
    advertisements jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT network_workers_advertisements_check CHECK ((jsonb_typeof(advertisements) = 'array'::text)),
    CONSTRAINT network_workers_check CHECK (((boot_id IS NULL) = (online_until IS NULL))),
    CONSTRAINT network_workers_max_slots_check CHECK (((max_slots >= 1) AND (max_slots <= 64))),
    CONSTRAINT network_workers_revision_check CHECK ((revision > 0))
);

CREATE TABLE harvest_v2.product_sources (
    id uuid NOT NULL,
    product_key text NOT NULL,
    region text NOT NULL,
    provider text NOT NULL,
    endpoint text NOT NULL,
    credential_ref text NOT NULL,
    enabled boolean NOT NULL,
    revoked_at timestamptz,
    revision bigint DEFAULT 1 NOT NULL,
    member_version bigint DEFAULT 0 NOT NULL,
    member_count integer DEFAULT 0 NOT NULL,
    last_success_at timestamptz,
    last_sync_at timestamptz,
    last_sync_result text DEFAULT 'never'::text NOT NULL,
    sync_version bigint DEFAULT 0 NOT NULL,
    CONSTRAINT product_sources_check CHECK (((revoked_at IS NULL) OR (NOT enabled))),
    CONSTRAINT product_sources_credential_ref_check CHECK ((credential_ref ~ '^[a-z0-9][a-z0-9_-]{0,62}$'::text)),
    CONSTRAINT product_sources_endpoint_check CHECK (((octet_length(endpoint) >= 1) AND (octet_length(endpoint) <= 2048))),
    CONSTRAINT product_sources_last_sync_result_check CHECK ((last_sync_result = ANY (ARRAY['never'::text, 'ok'::text, 'credential_unavailable'::text, 'request_failed'::text, 'invalid_snapshot'::text, 'invalid_member'::text, 'snapshot_too_large'::text]))),
    CONSTRAINT product_sources_member_count_check CHECK ((member_count >= 0)),
    CONSTRAINT product_sources_member_version_check CHECK ((member_version >= 0)),
    CONSTRAINT product_sources_product_key_check CHECK ((product_key ~ '^[a-z0-9][a-z0-9_-]{0,62}$'::text)),
    CONSTRAINT product_sources_provider_check CHECK ((provider = ANY (ARRAY['steam'::text, 'web'::text]))),
    CONSTRAINT product_sources_region_check CHECK ((region = ANY (ARRAY['cn'::text, 'intl'::text]))),
    CONSTRAINT product_sources_revision_check CHECK ((revision > 0)),
    CONSTRAINT product_sources_sync_version_check CHECK ((sync_version >= 0))
);

CREATE TABLE harvest_v2.result_buffer (
    provider text NOT NULL,
    "position" bigint NOT NULL,
    source_key text NOT NULL,
    section text NOT NULL,
    condition_key text NOT NULL,
    operation text NOT NULL,
    content_hash text NOT NULL,
    observed_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    egress_region text NOT NULL,
    CONSTRAINT result_buffer_operation_check CHECK ((operation = ANY (ARRAY['updated'::text, 'confirmed'::text, 'sample'::text, 'partial'::text]))),
    CONSTRAINT result_buffer_position_check CHECK (("position" > 0))
);

CREATE TABLE harvest_v2.result_contents (
    provider text NOT NULL,
    content_hash text NOT NULL,
    data jsonb NOT NULL,
    CONSTRAINT result_contents_content_hash_check CHECK ((length(content_hash) = 64)),
    CONSTRAINT result_contents_data_check CHECK ((jsonb_typeof(data) = ANY (ARRAY['object'::text, 'array'::text])))
);

CREATE TABLE harvest_v2.result_heads (
    provider text NOT NULL,
    "position" bigint DEFAULT 0 NOT NULL,
    retained_through bigint DEFAULT 0 NOT NULL,
    CONSTRAINT result_heads_check CHECK (((retained_through >= 0) AND (retained_through <= "position"))),
    CONSTRAINT result_heads_position_check CHECK (("position" >= 0)),
    CONSTRAINT result_heads_provider_check CHECK ((provider = ANY (ARRAY['steam'::text, 'web'::text])))
);

CREATE TABLE harvest_v2.result_retention (
    singleton boolean NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    buffer_days integer NOT NULL,
    run_days integer DEFAULT 30 NOT NULL,
    work_days integer DEFAULT 14 NOT NULL,
    orphan_days integer DEFAULT 30 NOT NULL,
    CONSTRAINT result_retention_buffer_days_check CHECK (((buffer_days >= 1) AND (buffer_days <= 90))),
    CONSTRAINT result_retention_orphan_days_check CHECK (((orphan_days >= 2) AND (orphan_days <= 180))),
    CONSTRAINT result_retention_revision_check CHECK ((revision > 0)),
    CONSTRAINT result_retention_run_covers_work CHECK ((run_days >= work_days)),
    CONSTRAINT result_retention_run_days_check CHECK (((run_days >= 2) AND (run_days <= 180))),
    CONSTRAINT result_retention_singleton_check CHECK (singleton),
    CONSTRAINT result_retention_work_days_check CHECK (((work_days >= 2) AND (work_days <= 90)))
);

CREATE TABLE harvest_v2.run_items (
    id uuid NOT NULL,
    run_id uuid NOT NULL,
    canonical_source_key text NOT NULL,
    scope_key text NOT NULL,
    scope jsonb NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    lease_id uuid,
    lease_owner text,
    lease_generation bigint DEFAULT 0 NOT NULL,
    lease_until timestamptz,
    available_at timestamptz DEFAULT clock_timestamp() NOT NULL,
    started_at timestamptz,
    finished_at timestamptz,
    reason text,
    attempts integer DEFAULT 0 NOT NULL,
    prior_success_at timestamptz,
    shared_work_id uuid,
    requested_at timestamptz,
    attempt_limit integer,
    prior_partial boolean DEFAULT false NOT NULL,
    CONSTRAINT run_items_attempt_limit_check CHECK (((attempt_limit >= 1) AND (attempt_limit <= 5))),
    CONSTRAINT run_items_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT run_items_check CHECK (((state <> 'leased'::text) OR ((lease_id IS NOT NULL) AND (lease_owner IS NOT NULL) AND (lease_until IS NOT NULL)))),
    CONSTRAINT run_items_finished_state_check CHECK (((state = ANY (ARRAY['completed'::text, 'partial'::text, 'failed'::text, 'cancelled'::text, 'expired'::text])) = (finished_at IS NOT NULL))),
    CONSTRAINT run_items_lease_generation_check CHECK ((lease_generation >= 0)),
    CONSTRAINT run_items_scope_check CHECK ((jsonb_typeof(scope) = 'object'::text)),
    CONSTRAINT run_items_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'leased'::text, 'completed'::text, 'partial'::text, 'failed'::text, 'cancelled'::text, 'expired'::text])))
);

CREATE TABLE harvest_v2.run_sources (
    run_id uuid NOT NULL,
    canonical_source_key text NOT NULL,
    product_source_id uuid NOT NULL
);

CREATE TABLE harvest_v2.source_members (
    product_source_id uuid NOT NULL,
    canonical_source_key text NOT NULL,
    CONSTRAINT source_members_canonical_source_key_check CHECK (((octet_length(canonical_source_key) >= 1) AND (octet_length(canonical_source_key) <= 1024)))
);

CREATE TABLE harvest_v2.source_routes (
    provider text NOT NULL,
    source_key text NOT NULL,
    kind text NOT NULL,
    resolver text DEFAULT ''::text NOT NULL,
    egress_group text NOT NULL,
    outcome text NOT NULL,
    last_seen_at timestamptz NOT NULL,
    last_success_at timestamptz,
    failures integer DEFAULT 0 NOT NULL,
    latency_millis bigint DEFAULT 0 NOT NULL,
    unavailable_until timestamptz,
    CONSTRAINT source_routes_failures_check CHECK ((failures >= 0)),
    CONSTRAINT source_routes_latency_millis_check CHECK ((latency_millis >= 0)),
    CONSTRAINT source_routes_outcome_check CHECK ((outcome = ANY (ARRAY['reachable'::text, 'transport_failure'::text])))
);

CREATE TABLE harvest_v2.work_receipts (
    work_id uuid NOT NULL,
    lease_generation bigint NOT NULL,
    lease_id uuid NOT NULL,
    lease_owner text NOT NULL,
    digest bytea NOT NULL,
    work_state text NOT NULL,
    result_state text NOT NULL,
    accepted_at timestamptz DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT work_receipts_digest_check CHECK ((octet_length(digest) = 32)),
    CONSTRAINT work_receipts_lease_generation_check CHECK ((lease_generation > 0)),
    CONSTRAINT work_receipts_result_state_check CHECK ((result_state = ANY (ARRAY['succeeded'::text, 'partial'::text, 'failed'::text]))),
    CONSTRAINT work_receipts_work_state_check CHECK ((work_state = ANY (ARRAY['pending'::text, 'completed'::text, 'partial'::text, 'failed'::text])))
);

ALTER TABLE ONLY harvest_v2.collection_plans
    ADD CONSTRAINT collection_plans_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.collection_plans
    ADD CONSTRAINT collection_plans_provider_kind_key UNIQUE (provider, kind);

ALTER TABLE ONLY harvest_v2.collection_request_runs
    ADD CONSTRAINT collection_request_runs_pkey PRIMARY KEY (request_id, run_id);

ALTER TABLE ONLY harvest_v2.collection_request_runs
    ADD CONSTRAINT collection_request_runs_run_id_key UNIQUE (run_id);

ALTER TABLE ONLY harvest_v2.collection_requests
    ADD CONSTRAINT collection_requests_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.collection_runs
    ADD CONSTRAINT collection_runs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.collection_runs
    ADD CONSTRAINT collection_runs_plan_id_slot_at_key UNIQUE (plan_id, slot_at);

ALTER TABLE ONLY harvest_v2.current_results
    ADD CONSTRAINT current_results_pkey PRIMARY KEY (provider, source_key, section, condition_key);

ALTER TABLE ONLY harvest_v2.network_accounts
    ADD CONSTRAINT network_accounts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_work_id_generation_key UNIQUE (work_id, generation);

ALTER TABLE ONLY harvest_v2.network_group_leases
    ADD CONSTRAINT network_group_leases_pkey PRIMARY KEY (egress_group);

ALTER TABLE ONLY harvest_v2.network_nodes
    ADD CONSTRAINT network_nodes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.network_nodes
    ADD CONSTRAINT network_nodes_worker_id_profile_path_id_key UNIQUE (worker_id, profile, path_id);

ALTER TABLE ONLY harvest_v2.network_policies
    ADD CONSTRAINT network_policies_pkey PRIMARY KEY (egress_group, class);

ALTER TABLE ONLY harvest_v2.network_workers
    ADD CONSTRAINT network_workers_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.product_sources
    ADD CONSTRAINT product_sources_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.result_buffer
    ADD CONSTRAINT result_buffer_pkey PRIMARY KEY (provider, "position");

ALTER TABLE ONLY harvest_v2.result_contents
    ADD CONSTRAINT result_contents_pkey PRIMARY KEY (provider, content_hash);

ALTER TABLE ONLY harvest_v2.result_heads
    ADD CONSTRAINT result_heads_pkey PRIMARY KEY (provider);

ALTER TABLE ONLY harvest_v2.result_retention
    ADD CONSTRAINT result_retention_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY harvest_v2.run_items
    ADD CONSTRAINT run_items_pkey PRIMARY KEY (id);

ALTER TABLE ONLY harvest_v2.run_items
    ADD CONSTRAINT run_items_run_id_canonical_source_key_scope_key_key UNIQUE (run_id, canonical_source_key, scope_key);

ALTER TABLE ONLY harvest_v2.run_sources
    ADD CONSTRAINT run_sources_pkey PRIMARY KEY (run_id, canonical_source_key, product_source_id);

ALTER TABLE ONLY harvest_v2.source_members
    ADD CONSTRAINT source_members_pkey PRIMARY KEY (product_source_id, canonical_source_key);

ALTER TABLE ONLY harvest_v2.source_routes
    ADD CONSTRAINT source_routes_pkey PRIMARY KEY (provider, source_key, kind, resolver, egress_group);

ALTER TABLE ONLY harvest_v2.work_receipts
    ADD CONSTRAINT work_receipts_pkey PRIMARY KEY (work_id, lease_generation);

CREATE INDEX collection_claim_items ON harvest_v2.run_items USING btree (run_id, prior_success_at NULLS FIRST, available_at, id) WHERE (state = ANY (ARRAY['pending'::text, 'leased'::text]));

CREATE UNIQUE INDEX collection_one_active_run ON harvest_v2.collection_runs USING btree (plan_id) WHERE (state <> 'finished'::text);

CREATE INDEX collection_plans_due ON harvest_v2.collection_plans USING btree (next_slot_at, id) WHERE enabled;

CREATE INDEX collection_request_expiry ON harvest_v2.collection_requests USING btree (expires_at);

CREATE INDEX collection_request_owner ON harvest_v2.collection_requests USING btree (product_source_id, created_at);

CREATE INDEX collection_run_lease_expiry ON harvest_v2.run_items USING btree (run_id, lease_until) WHERE (state = 'leased'::text);

CREATE INDEX collection_run_retention ON harvest_v2.collection_runs USING btree (finished_at, id) WHERE (state = 'finished'::text);

CREATE INDEX collection_running_runs ON harvest_v2.collection_runs USING btree (window_end, last_claim_at, id) WHERE (state = 'running'::text);

CREATE INDEX collection_shared_work ON harvest_v2.run_items USING btree (shared_work_id) WHERE (shared_work_id IS NOT NULL);

CREATE INDEX collection_success_history ON harvest_v2.run_items USING btree (canonical_source_key, scope_key, finished_at, run_id) WHERE (state = 'completed'::text);

CREATE INDEX collection_work_match ON harvest_v2.run_items USING btree (canonical_source_key, scope_key, run_id) WHERE ((state = ANY (ARRAY['pending'::text, 'leased'::text, 'completed'::text])) AND (shared_work_id IS NULL));

CREATE INDEX current_results_content ON harvest_v2.current_results USING btree (provider, content_hash);

CREATE INDEX network_grant_account_window ON harvest_v2.network_grants USING btree (account_id, reserved_at) WHERE (account_id IS NOT NULL);

CREATE INDEX network_grant_group_window ON harvest_v2.network_grants USING btree (egress_group, class, reserved_at);

CREATE INDEX network_grants_egress_window ON harvest_v2.network_grants USING btree (egress_group, class, expires_at);

CREATE INDEX network_grants_node_active ON harvest_v2.network_grants USING btree (node_id, expires_at) WHERE (settled_at IS NULL);

CREATE INDEX network_grants_prune ON harvest_v2.network_grants USING btree (expires_at, id);

CREATE INDEX network_grants_recent ON harvest_v2.network_grants USING btree (egress_group, class, settled_at) WHERE (latency_millis > 0);

CREATE INDEX network_grants_worker_active ON harvest_v2.network_grants USING btree (worker_id, expires_at) WHERE (settled_at IS NULL);

CREATE INDEX network_nodes_by_worker ON harvest_v2.network_nodes USING btree (worker_id, egress_group, id) WHERE enabled;

CREATE INDEX product_sources_active_provider_idx ON harvest_v2.product_sources USING btree (provider, id) WHERE (enabled AND (revoked_at IS NULL));

CREATE UNIQUE INDEX product_sources_current_identity_idx ON harvest_v2.product_sources USING btree (product_key, region, provider) WHERE (revoked_at IS NULL);

CREATE INDEX result_buffer_content ON harvest_v2.result_buffer USING btree (provider, content_hash);

CREATE INDEX result_buffer_source ON harvest_v2.result_buffer USING btree (provider, source_key, "position");

CREATE INDEX result_orphan_scan ON harvest_v2.current_results USING btree (provider, received_at, "position");

CREATE INDEX source_members_key_idx ON harvest_v2.source_members USING btree (canonical_source_key, product_source_id);

CREATE INDEX source_routes_expiry ON harvest_v2.source_routes USING btree (last_seen_at);

ALTER TABLE ONLY harvest_v2.collection_request_runs
    ADD CONSTRAINT collection_request_runs_request_id_fkey FOREIGN KEY (request_id) REFERENCES harvest_v2.collection_requests(id) ON DELETE CASCADE;

ALTER TABLE ONLY harvest_v2.collection_request_runs
    ADD CONSTRAINT collection_request_runs_run_id_fkey FOREIGN KEY (run_id) REFERENCES harvest_v2.collection_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY harvest_v2.collection_requests
    ADD CONSTRAINT collection_requests_product_source_id_fkey FOREIGN KEY (product_source_id) REFERENCES harvest_v2.product_sources(id);

ALTER TABLE ONLY harvest_v2.collection_runs
    ADD CONSTRAINT collection_runs_plan_id_fkey FOREIGN KEY (plan_id) REFERENCES harvest_v2.collection_plans(id);

ALTER TABLE ONLY harvest_v2.current_results
    ADD CONSTRAINT current_results_provider_content_hash_fkey FOREIGN KEY (provider, content_hash) REFERENCES harvest_v2.result_contents(provider, content_hash);

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_account_id_fkey FOREIGN KEY (account_id) REFERENCES harvest_v2.network_accounts(id);

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_egress_group_class_fkey FOREIGN KEY (egress_group, class) REFERENCES harvest_v2.network_policies(egress_group, class);

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_node_id_fkey FOREIGN KEY (node_id) REFERENCES harvest_v2.network_nodes(id);

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_work_id_fkey FOREIGN KEY (work_id) REFERENCES harvest_v2.run_items(id) ON DELETE CASCADE;

ALTER TABLE ONLY harvest_v2.network_grants
    ADD CONSTRAINT network_grants_worker_id_fkey FOREIGN KEY (worker_id) REFERENCES harvest_v2.network_workers(id);

ALTER TABLE ONLY harvest_v2.network_group_leases
    ADD CONSTRAINT network_group_leases_worker_id_fkey FOREIGN KEY (worker_id) REFERENCES harvest_v2.network_workers(id);

ALTER TABLE ONLY harvest_v2.network_nodes
    ADD CONSTRAINT network_nodes_worker_id_fkey FOREIGN KEY (worker_id) REFERENCES harvest_v2.network_workers(id);

ALTER TABLE ONLY harvest_v2.network_policies
    ADD CONSTRAINT network_policies_account_id_fkey FOREIGN KEY (account_id) REFERENCES harvest_v2.network_accounts(id);

ALTER TABLE ONLY harvest_v2.result_buffer
    ADD CONSTRAINT result_buffer_provider_content_hash_fkey FOREIGN KEY (provider, content_hash) REFERENCES harvest_v2.result_contents(provider, content_hash);

ALTER TABLE ONLY harvest_v2.result_buffer
    ADD CONSTRAINT result_buffer_provider_fkey FOREIGN KEY (provider) REFERENCES harvest_v2.result_heads(provider);

ALTER TABLE ONLY harvest_v2.result_contents
    ADD CONSTRAINT result_contents_provider_fkey FOREIGN KEY (provider) REFERENCES harvest_v2.result_heads(provider);

ALTER TABLE ONLY harvest_v2.run_items
    ADD CONSTRAINT run_items_run_id_fkey FOREIGN KEY (run_id) REFERENCES harvest_v2.collection_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY harvest_v2.run_items
    ADD CONSTRAINT run_items_shared_work_id_fkey FOREIGN KEY (shared_work_id) REFERENCES harvest_v2.run_items(id) ON DELETE SET NULL;

ALTER TABLE ONLY harvest_v2.run_sources
    ADD CONSTRAINT run_sources_product_source_id_fkey FOREIGN KEY (product_source_id) REFERENCES harvest_v2.product_sources(id);

ALTER TABLE ONLY harvest_v2.run_sources
    ADD CONSTRAINT run_sources_run_id_fkey FOREIGN KEY (run_id) REFERENCES harvest_v2.collection_runs(id) ON DELETE CASCADE;

ALTER TABLE ONLY harvest_v2.source_members
    ADD CONSTRAINT source_members_product_source_id_fkey FOREIGN KEY (product_source_id) REFERENCES harvest_v2.product_sources(id);

ALTER TABLE ONLY harvest_v2.work_receipts
    ADD CONSTRAINT work_receipts_work_id_fkey FOREIGN KEY (work_id) REFERENCES harvest_v2.run_items(id) ON DELETE CASCADE;

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.account_usage(account_name text, window_start timestamptz) RETURNS bigint
    LANGUAGE sql STABLE
    AS $$
SELECT coalesce(sum(requests-coalesce(unused,0)),0)::bigint
FROM harvest_v2.network_grants
WHERE account_id=account_name AND reserved_at>=window_start
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.group_usage(group_name text, request_class text, window_start timestamptz, at_time timestamptz) RETURNS TABLE(booked bigint, active bigint)
    LANGUAGE sql STABLE
    AS $$
SELECT coalesce(sum(requests-coalesce(unused,0)) FILTER (WHERE reserved_at>=window_start),0)::bigint,
       coalesce(sum(slots) FILTER (WHERE settled_at IS NULL AND expires_at>at_time),0)::bigint
FROM harvest_v2.network_grants
WHERE egress_group=group_name AND class=request_class
  AND (reserved_at>=window_start OR (settled_at IS NULL AND expires_at>at_time))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.network_window_start(at_time timestamptz, seconds integer) RETURNS timestamptz
    LANGUAGE sql IMMUTABLE STRICT
    AS $$
SELECT to_timestamp(floor(extract(epoch FROM at_time)/seconds)*seconds)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.route_scope_matches(provider text, scope jsonb, region text, egress_set text) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $$
SELECT CASE WHEN provider = 'steam' THEN egress_set = 'INTL'
    ELSE coalesce(scope->>'egress_region',region) = region AND coalesce(scope->>'egress_set',egress_set) = egress_set END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.source_route_latency(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS bigint
    LANGUAGE sql STABLE
    AS $$
SELECT coalesce((
    SELECT CASE WHEN sr.latency_millis>0 AND sr.outcome='reachable'
        AND sr.last_success_at>statement_timestamp()-interval '8 days' THEN least(90,sr.latency_millis/100) ELSE 0 END
    FROM harvest_v2.source_routes sr
    WHERE sr.provider=provider_name AND sr.source_key=source_name AND sr.kind=kind_name
      AND sr.resolver=coalesce(scope->>'resolver','') AND sr.egress_group=group_name
), 0)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.source_route_rank(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS integer
    LANGUAGE sql STABLE
    AS $$
SELECT coalesce((
    SELECT CASE WHEN sr.unavailable_until>statement_timestamp() THEN 2
        WHEN sr.outcome='reachable' AND sr.last_success_at>statement_timestamp()-interval '8 days' THEN 0 ELSE 1 END
    FROM harvest_v2.source_routes sr
    WHERE sr.provider=provider_name AND sr.source_key=source_name AND sr.kind=kind_name
      AND sr.resolver=coalesce(scope->>'resolver','') AND sr.egress_group=group_name
), 1)
$$;
-- +goose StatementEnd

CREATE VIEW harvest_v2.network_ready_routes AS
 SELECT DISTINCT n.egress_group,
    n.egress_set,
    n.region,
    n.worker_id,
    n.id AS node_id,
    p.class,
        CASE
            WHEN ((ad.path ->> 'state'::text) = 'healthy'::text) THEN 0
            ELSE 1
        END AS health,
    GREATEST((0)::bigint, LEAST((p.requests - used.booked),
        CASE
            WHEN (a.requests > 0) THEN (a.requests - harvest_v2.account_usage(a.id, harvest_v2.network_window_start(t.at_time, a.window_seconds)))
            ELSE (p.requests)::bigint
        END,
        CASE
            WHEN (a.daily_limit > 0) THEN (a.daily_limit - harvest_v2.account_usage(a.id, date_trunc('day'::text, t.at_time, 'UTC'::text)))
            ELSE (p.requests)::bigint
        END)) AS requests_left
   FROM (((((((harvest_v2.network_nodes n
     CROSS JOIN ( SELECT statement_timestamp() AS at_time) t)
     JOIN harvest_v2.network_workers w ON (((w.id = n.worker_id) AND w.enabled AND (w.online_until > t.at_time))))
     JOIN harvest_v2.network_group_leases g ON (((g.egress_group = n.egress_group) AND (g.worker_id = w.id) AND (g.boot_id = w.boot_id) AND (g.expires_at > t.at_time))))
     JOIN harvest_v2.network_policies p ON (((p.egress_group = n.egress_group) AND p.enabled)))
     LEFT JOIN harvest_v2.network_accounts a ON ((a.id = p.account_id)))
     CROSS JOIN LATERAL jsonb_array_elements(w.advertisements) ad(path))
     CROSS JOIN LATERAL harvest_v2.group_usage(p.egress_group, p.class, harvest_v2.network_window_start(t.at_time, p.window_seconds), t.at_time) used(booked, active))
  WHERE (n.enabled AND ((ad.path ->> 'id'::text) = n.path_id) AND ((ad.path ->> 'profile'::text) = n.profile) AND (upper((ad.path ->> 'region'::text)) = n.region) AND ((ad.path ->> 'state'::text) = ANY (ARRAY['healthy'::text, 'degraded'::text])) AND (LEAST(COALESCE(((ad.path ->> 'capacity'::text))::integer, 0),
        CASE
            WHEN ((ad.path ->> 'state'::text) = 'degraded'::text) THEN 1
            ELSE 2147483647
        END) > GREATEST((COALESCE(((ad.path ->> 'in_flight'::text))::integer, 0))::bigint, COALESCE(( SELECT sum(x.slots) AS sum
           FROM harvest_v2.network_grants x
          WHERE ((x.node_id = n.id) AND (x.settled_at IS NULL) AND (x.expires_at > t.at_time))), (0)::bigint))) AND ((p.cooldown_until IS NULL) OR (p.cooldown_until <= t.at_time)) AND ((p.account_id IS NULL) OR (a.enabled AND ((a.cooldown_until IS NULL) OR (a.cooldown_until <= t.at_time)))) AND (w.max_slots > COALESCE(( SELECT sum(x.slots) AS sum
           FROM harvest_v2.network_grants x
          WHERE ((x.worker_id = w.id) AND (x.settled_at IS NULL) AND (x.expires_at > t.at_time))), (0)::bigint)) AND (p.concurrency > used.active));

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.route_allows_work(provider_name text, source_name text, kind_name text, scope jsonb, candidate_group text, candidate_class text, available_at timestamptz, request_count integer) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
SELECT candidate_group = '' OR NOT EXISTS (
    SELECT 1 FROM harvest_v2.network_ready_routes alternative
    WHERE alternative.egress_group<>candidate_group AND alternative.class=candidate_class AND alternative.requests_left>=request_count
        AND harvest_v2.route_scope_matches(provider_name,scope,alternative.region,alternative.egress_set)
        AND (harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,alternative.egress_group)*1000
             + alternative.health*100 + harvest_v2.source_route_latency(provider_name,source_name,kind_name,scope,alternative.egress_group))
         < (harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,candidate_group)*1000
             + coalesce((SELECT min(current_route.health) FROM harvest_v2.network_ready_routes current_route
                 WHERE current_route.egress_group=candidate_group AND current_route.class=candidate_class),0)*100
             + harvest_v2.source_route_latency(provider_name,source_name,kind_name,scope,candidate_group))
        AND (available_at > statement_timestamp()-interval '30 seconds'
            OR harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,candidate_group)=2)
)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.equivalent_web_result(run_key uuid, kind_name text, source_name text,
    region_name text, group_name text, automatic boolean) RETURNS boolean LANGUAGE sql STABLE AS $$
SELECT EXISTS (
    SELECT 1 FROM harvest_v2.collection_runs run
    JOIN harvest_v2.current_results evidence
      ON evidence.provider='web' AND evidence.source_key=source_name
     AND evidence.section=CASE kind_name WHEN 'web.http' THEN 'http' WHEN 'web.tls' THEN 'tls' END
    WHERE run.id=run_key
      AND evidence.observed_at>=run.window_start AND evidence.observed_at<run.window_end
      AND (automatic AND kind_name='web.http' OR
           (upper(evidence.egress_region)=region_name AND evidence.egress_group=group_name))
      AND (
        kind_name='web.tls' AND evidence.condition_key=format('{"egress_region":%s}',to_json(region_name))
        OR kind_name='web.http' AND run.plan_id IS NOT NULL
          AND EXISTS (SELECT FROM harvest_v2.result_contents payload
            WHERE payload.provider=evidence.provider AND payload.content_hash=evidence.content_hash
              AND payload.data->>'status' ~ '^2[0-9][0-9]$')
          AND EXISTS (SELECT FROM harvest_v2.current_results page
            JOIN harvest_v2.result_contents html ON (html.provider,html.content_hash)=(page.provider,page.content_hash)
            WHERE page.provider='web' AND page.source_key=evidence.source_key AND page.section='html'
              AND page.egress_region=evidence.egress_region AND page.egress_group=evidence.egress_group
              AND page.observed_at=evidence.observed_at AND html.data->>'metadata_scope' IS DISTINCT FROM 'prefix')
      )
)
$$;
-- +goose StatementEnd

INSERT INTO harvest_v2.result_heads(provider) VALUES ('steam'),('web');
INSERT INTO harvest_v2.result_retention(singleton,buffer_days) VALUES (true,14);

-- +goose Down
DROP SCHEMA harvest_v2 CASCADE;
