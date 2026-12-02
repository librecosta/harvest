-- +goose Up
ALTER TABLE harvest_v2.network_nodes ADD COLUMN egress_set text NOT NULL DEFAULT ''
    CHECK (egress_set = '' OR (egress_set = 'CN' AND upper(region) = 'CN') OR (egress_set = 'INTL' AND upper(region) NOT IN ('CN','INTL','AUTO')));
UPDATE harvest_v2.network_nodes SET egress_set = 'CN' WHERE upper(region) = 'CN';

ALTER TABLE harvest_v2.network_grants
    ADD COLUMN egress_set text NOT NULL DEFAULT '',
    ADD COLUMN failure_stage text NOT NULL DEFAULT '',
    ADD COLUMN result_code text NOT NULL DEFAULT '',
    ADD COLUMN reassigned boolean NOT NULL DEFAULT false;
ALTER TABLE harvest_v2.run_items ADD COLUMN attempt_limit integer CHECK (attempt_limit BETWEEN 1 AND 5),
    ADD COLUMN prior_partial boolean NOT NULL DEFAULT false;
ALTER TABLE harvest_v2.work_receipts DROP CONSTRAINT work_receipts_work_state_check,
    ADD CONSTRAINT work_receipts_work_state_check CHECK (work_state IN ('pending','completed','partial','failed'));

CREATE TABLE harvest_v2.source_routes (
    provider text NOT NULL,
    source_key text NOT NULL,
    kind text NOT NULL,
    resolver text NOT NULL DEFAULT '',
    egress_group text NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('reachable','transport_failure')),
    last_seen_at timestamptz NOT NULL,
    last_success_at timestamptz,
    failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    latency_millis bigint NOT NULL DEFAULT 0 CHECK (latency_millis >= 0),
    unavailable_until timestamptz,
    PRIMARY KEY (provider,source_key,kind,resolver,egress_group)
);
CREATE INDEX source_routes_expiry ON harvest_v2.source_routes (last_seen_at);

UPDATE harvest_v2.collection_plans p SET scopes = (
    SELECT jsonb_agg(CASE WHEN p.provider = 'steam' THEN (s - 'egress_region' - 'egress_set') || '{"egress_set":"INTL"}'::jsonb
        WHEN p.kind IN ('web.assets','web.robots','web.sitemap','web.rdap') THEN s - 'egress_region' - 'egress_set'
        WHEN s->>'egress_region'='INTL' THEN (s - 'egress_region') || '{"egress_set":"INTL"}'::jsonb
        ELSE s END ORDER BY ord)
    FROM jsonb_array_elements(p.scopes) WITH ORDINALITY AS a(s,ord)
), revision = revision + 1, updated_at = clock_timestamp()
WHERE p.provider = 'steam' OR p.kind IN ('web.assets','web.robots','web.sitemap','web.rdap')
   OR p.scopes @> '[{"egress_region":"INTL"}]'::jsonb;

-- Existing fixed HTTP observations keep their regions and share compatible
-- responses with an additional content acquisition scope.
UPDATE harvest_v2.collection_plans p
SET scopes=p.scopes||'[{}]'::jsonb,revision=p.revision+1,updated_at=clock_timestamp()
WHERE p.kind='web.http' AND jsonb_array_length(p.scopes)<16
  AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(p.scopes) AS scope
    WHERE scope->>'egress_region' IS NULL AND scope->>'egress_set' IS NULL);

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.route_scope_matches(provider text, scope jsonb, region text, egress_set text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
SELECT CASE WHEN provider = 'steam' THEN egress_set = 'INTL'
    ELSE coalesce(scope->>'egress_region',region) = region AND coalesce(scope->>'egress_set',egress_set) = egress_set END
$$;
-- +goose StatementEnd

CREATE VIEW harvest_v2.network_ready_routes AS
SELECT DISTINCT n.egress_group,n.egress_set,n.region,n.worker_id,n.id AS node_id,p.class,
    CASE WHEN ad.path->>'state'='healthy' THEN 0 ELSE 1 END AS health
FROM harvest_v2.network_nodes n
JOIN harvest_v2.network_workers w ON w.id=n.worker_id AND w.enabled AND w.online_until>clock_timestamp()
JOIN harvest_v2.network_group_leases g ON g.egress_group=n.egress_group AND g.worker_id=w.id AND g.boot_id=w.boot_id AND g.expires_at>clock_timestamp()
JOIN harvest_v2.network_policies p ON p.egress_group=n.egress_group AND p.enabled
LEFT JOIN harvest_v2.network_accounts a ON a.id=p.account_id
CROSS JOIN LATERAL jsonb_array_elements(w.advertisements) ad(path)
WHERE n.enabled AND ad.path->>'id'=n.path_id AND ad.path->>'profile'=n.profile AND upper(ad.path->>'region')=n.region
  AND ad.path->>'state' IN ('healthy','degraded')
  AND coalesce((ad.path->>'capacity')::integer,0) > coalesce((ad.path->>'in_flight')::integer,0)
  AND (p.cooldown_until IS NULL OR p.cooldown_until<=clock_timestamp())
  AND (p.account_id IS NULL OR a.enabled AND (a.cooldown_until IS NULL OR a.cooldown_until<=clock_timestamp()))
  AND w.max_slots > coalesce((SELECT sum(x.slots) FROM harvest_v2.network_grants x
      WHERE x.worker_id=w.id AND x.settled_at IS NULL AND x.expires_at>clock_timestamp()),0)
  AND p.concurrency > coalesce((SELECT sum(x.slots) FROM harvest_v2.network_grants x
      WHERE x.egress_group=p.egress_group AND x.class=p.class AND x.settled_at IS NULL AND x.expires_at>clock_timestamp()),0)
  AND p.requests > coalesce((SELECT sum(x.requests-coalesce(x.unused,0)) FROM harvest_v2.network_grants x
      WHERE x.egress_group=p.egress_group AND x.class=p.class
        AND x.expires_at>to_timestamp(floor(extract(epoch FROM clock_timestamp())/p.window_seconds)*p.window_seconds)),0)
  AND (coalesce(a.requests,0)=0 OR a.requests > coalesce((SELECT sum(x.requests-coalesce(x.unused,0)) FROM harvest_v2.network_grants x
      WHERE x.account_id=a.id AND x.expires_at>to_timestamp(floor(extract(epoch FROM clock_timestamp())/nullif(a.window_seconds,0))*a.window_seconds)),0))
  AND (coalesce(a.daily_limit,0)=0 OR a.daily_limit > coalesce((SELECT sum(x.requests-coalesce(x.unused,0)) FROM harvest_v2.network_grants x
      WHERE x.account_id=a.id AND x.expires_at>date_trunc('day',clock_timestamp(),'UTC')),0));

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.source_route_rank(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS integer
LANGUAGE sql STABLE AS $$
SELECT coalesce((
    SELECT CASE WHEN sr.unavailable_until>statement_timestamp() THEN 2
        WHEN sr.outcome='reachable' AND sr.last_success_at>statement_timestamp()-interval '1 day' THEN 0 ELSE 1 END
    FROM harvest_v2.source_routes sr
    WHERE sr.provider=provider_name AND sr.source_key=source_name AND sr.kind=kind_name
      AND sr.resolver=coalesce(scope->>'resolver','') AND sr.egress_group=group_name
), 1)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.source_route_latency(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS bigint
LANGUAGE sql STABLE AS $$
SELECT coalesce((
    SELECT CASE WHEN sr.latency_millis>0 AND sr.outcome='reachable'
        AND sr.last_success_at>statement_timestamp()-interval '1 day' THEN least(90,sr.latency_millis/100) ELSE 0 END
    FROM harvest_v2.source_routes sr
    WHERE sr.provider=provider_name AND sr.source_key=source_name AND sr.kind=kind_name
      AND sr.resolver=coalesce(scope->>'resolver','') AND sr.egress_group=group_name
), 0)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION harvest_v2.route_allows_work(provider_name text, source_name text, kind_name text, scope jsonb,
    candidate_group text, candidate_class text, available_at timestamptz) RETURNS boolean
LANGUAGE sql STABLE AS $$
SELECT candidate_group = '' OR NOT EXISTS (
    SELECT 1 FROM harvest_v2.network_ready_routes alternative
    WHERE alternative.egress_group<>candidate_group AND alternative.class=candidate_class
        AND harvest_v2.route_scope_matches(provider_name,scope,alternative.region,alternative.egress_set)
        AND (harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,alternative.egress_group)*1000
             + alternative.health*100 + harvest_v2.source_route_latency(provider_name,source_name,kind_name,scope,alternative.egress_group))
         < (harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,candidate_group)*1000
             + coalesce((SELECT min(current_route.health) FROM harvest_v2.network_ready_routes current_route
                 WHERE current_route.egress_group=candidate_group AND current_route.class=candidate_class),0)*100
             + harvest_v2.source_route_latency(provider_name,source_name,kind_name,scope,candidate_group))
        AND (available_at > statement_timestamp()-interval '5 seconds'
            OR harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,candidate_group)=2)
)
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION harvest_v2.route_allows_work(text,text,text,jsonb,text,text,timestamptz);
DROP FUNCTION harvest_v2.source_route_latency(text,text,text,jsonb,text);
DROP FUNCTION harvest_v2.source_route_rank(text,text,text,jsonb,text);
DROP VIEW harvest_v2.network_ready_routes;
DROP FUNCTION harvest_v2.route_scope_matches(text,jsonb,text,text);
DROP TABLE harvest_v2.source_routes;
DELETE FROM harvest_v2.work_receipts WHERE work_state = 'pending';
ALTER TABLE harvest_v2.work_receipts DROP CONSTRAINT work_receipts_work_state_check,
    ADD CONSTRAINT work_receipts_work_state_check CHECK (work_state IN ('completed','partial','failed'));
ALTER TABLE harvest_v2.run_items DROP COLUMN attempt_limit, DROP COLUMN prior_partial;
ALTER TABLE harvest_v2.network_grants DROP COLUMN egress_set, DROP COLUMN failure_stage, DROP COLUMN result_code, DROP COLUMN reassigned;
ALTER TABLE harvest_v2.collection_plans p SET scopes = (
    SELECT jsonb_agg(s - 'egress_set' ORDER BY ord) FROM jsonb_array_elements(p.scopes) WITH ORDINALITY AS a(s,ord)
);
ALTER TABLE harvest_v2.network_nodes DROP COLUMN egress_set;
