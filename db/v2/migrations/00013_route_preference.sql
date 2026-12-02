-- +goose Up
-- Keep one weekly interval plus a day of scheduling slack. A ready preferred
-- path gets a short head start, while busy paths never block another claim.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION harvest_v2.source_route_rank(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS integer
LANGUAGE sql STABLE AS $$
SELECT coalesce((
    SELECT CASE WHEN sr.unavailable_until>statement_timestamp() THEN 2
        WHEN sr.outcome='reachable' AND sr.last_success_at>statement_timestamp()-interval '8 days' THEN 0 ELSE 1 END
    FROM harvest_v2.source_routes sr
    WHERE sr.provider=provider_name AND sr.source_key=source_name AND sr.kind=kind_name
      AND sr.resolver=coalesce(scope->>'resolver','') AND sr.egress_group=group_name
), 1)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION harvest_v2.source_route_latency(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS bigint
LANGUAGE sql STABLE AS $$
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
CREATE OR REPLACE FUNCTION harvest_v2.route_allows_work(provider_name text, source_name text, kind_name text, scope jsonb,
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
        AND (available_at > statement_timestamp()-interval '30 seconds'
            OR harvest_v2.source_route_rank(provider_name,source_name,kind_name,scope,candidate_group)=2)
)
$$;
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION harvest_v2.source_route_rank(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS integer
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
CREATE OR REPLACE FUNCTION harvest_v2.source_route_latency(provider_name text, source_name text, kind_name text, scope jsonb, group_name text) RETURNS bigint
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
CREATE OR REPLACE FUNCTION harvest_v2.route_allows_work(provider_name text, source_name text, kind_name text, scope jsonb,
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
