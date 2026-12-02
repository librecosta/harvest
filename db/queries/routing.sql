-- name: RecordSourceRoute :exec
INSERT INTO harvest_v2.source_routes (provider, source_key, kind, resolver, egress_group, outcome, last_seen_at,
    last_success_at, failures, latency_millis, unavailable_until)
VALUES ($1,$2,$3,$4,$5,$6,clock_timestamp(),
    CASE WHEN $6 = 'reachable' THEN clock_timestamp() END, CASE WHEN $6 = 'reachable' THEN 0 ELSE 1 END, $7,
    CASE WHEN $6 = 'transport_failure' THEN clock_timestamp() + interval '20 seconds' END)
ON CONFLICT (provider, source_key, kind, resolver, egress_group) DO UPDATE SET outcome = excluded.outcome,
    last_seen_at = excluded.last_seen_at, last_success_at = coalesce(excluded.last_success_at, source_routes.last_success_at),
    failures = CASE WHEN excluded.outcome = 'reachable' THEN 0 ELSE least(20,source_routes.failures+1) END,
    latency_millis = excluded.latency_millis,
    unavailable_until = CASE WHEN excluded.outcome = 'transport_failure'
        THEN clock_timestamp() + least(300,20*(source_routes.failures+1))*interval '1 second' END;

-- name: PruneSourceRoutes :execrows
WITH expired AS (
    SELECT provider, source_key, kind, resolver, egress_group FROM harvest_v2.source_routes
    WHERE last_seen_at < clock_timestamp() - interval '14 days' ORDER BY last_seen_at LIMIT 512 FOR UPDATE SKIP LOCKED
)
DELETE FROM harvest_v2.source_routes r USING expired e
WHERE (r.provider,r.source_key,r.kind,r.resolver,r.egress_group) = (e.provider,e.source_key,e.kind,e.resolver,e.egress_group);

-- name: InitWorkAttemptLimit :exec
UPDATE harvest_v2.run_items SET attempt_limit = $2 WHERE id=$1 AND attempt_limit IS NULL;

-- name: CountWorkNetworkAttempts :one
SELECT count(*) FROM harvest_v2.network_grants
WHERE work_id=$1 AND generation < $2 AND (used>0 OR settled_at IS NULL AND expires_at<=clock_timestamp());

-- name: ExhaustExpiredRouteAttempts :exec
WITH expired AS (
    SELECT i.id FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id=i.run_id
    WHERE i.state='leased' AND i.lease_until<=clock_timestamp() AND i.attempt_limit IS NOT NULL
      AND (SELECT count(*) FROM harvest_v2.network_grants g WHERE g.work_id=i.id
           AND (g.used>0 OR g.settled_at IS NULL AND g.expires_at<=clock_timestamp())) >= i.attempt_limit
    ORDER BY i.lease_until LIMIT 256 FOR UPDATE OF i SKIP LOCKED
)
UPDATE harvest_v2.run_items i SET state=CASE WHEN prior_partial THEN 'partial' ELSE 'failed' END,
    finished_at=clock_timestamp(), reason='network_attempts_exhausted'
FROM expired e WHERE i.id=e.id;

-- name: MarkPriorCollectionPartial :exec
UPDATE harvest_v2.run_items SET prior_partial=true WHERE id=$1;

-- name: RecordNetworkRouteDiagnostic :exec
UPDATE harvest_v2.network_grants SET failure_stage=$2, result_code=$3, reassigned=$4
WHERE id=$1 AND settled_at IS NULL;

-- name: RunRouteDiagnostics :many
WITH attempts AS (
 SELECT n.*,lag(n.worker_id) OVER previous AS prior_worker,lag(n.egress_group) OVER previous AS prior_group
 FROM harvest_v2.run_items i JOIN harvest_v2.network_grants n ON n.work_id=coalesce(i.shared_work_id,i.id)
 WHERE i.run_id=$1
 WINDOW previous AS (PARTITION BY n.work_id ORDER BY n.generation)
)
SELECT n.worker_id,n.egress_group,n.egress_set,n.region,n.failure_stage,n.result_code,n.reassigned,
    coalesce((n.worker_id,n.egress_group)<>(n.prior_worker,n.prior_group),false)::boolean AS route_changed,
    coalesce(avg(n.latency_millis),0)::bigint AS average_latency_ms,count(*) AS count
FROM attempts n GROUP BY 1,2,3,4,5,6,7,8 ORDER BY count DESC,n.worker_id LIMIT 40;

-- name: RunCapacityRoutes :many
WITH live AS MATERIALIZED (
    SELECT DISTINCT n.egress_group,n.egress_set,n.region,p.requests,a.requests AS account_requests,a.daily_limit
    FROM harvest_v2.network_nodes n
    JOIN harvest_v2.network_workers w ON w.id=n.worker_id AND w.enabled AND w.online_until>statement_timestamp()
    JOIN harvest_v2.network_group_leases g ON g.egress_group=n.egress_group AND g.worker_id=w.id AND g.boot_id=w.boot_id AND g.expires_at>statement_timestamp()
    JOIN harvest_v2.network_policies p ON p.egress_group=n.egress_group AND p.enabled AND p.class=sqlc.arg(request_class)
    LEFT JOIN harvest_v2.network_accounts a ON a.id=p.account_id
    CROSS JOIN LATERAL jsonb_array_elements(w.advertisements) ad(path)
    WHERE n.enabled
      AND ad.path->>'id'=n.path_id AND ad.path->>'profile'=n.profile AND upper(ad.path->>'region')=n.region
      AND ad.path->>'state' IN ('healthy','degraded') AND (p.account_id IS NULL OR a.enabled)
), eligible AS (
  SELECT * FROM live WHERE requests>=sqlc.arg(request_count)::integer
    AND (coalesce(account_requests,0)=0 OR account_requests>=sqlc.arg(request_count)::integer)
    AND (coalesce(daily_limit,0)=0 OR daily_limit>=sqlc.arg(request_count)::integer)
), requirements AS (
    SELECT ARRAY(SELECT DISTINCT e.egress_group FROM eligible e
        WHERE harvest_v2.route_scope_matches(r.provider,i.scope,e.region,e.egress_set)
        ORDER BY e.egress_group)::text[] AS groups,
        NOT EXISTS (
            SELECT 1 FROM eligible e WHERE harvest_v2.route_scope_matches(r.provider,i.scope,e.region,e.egress_set)
             AND harvest_v2.source_route_rank(r.provider,i.canonical_source_key,r.kind,i.scope,e.egress_group)=0
        ) AS unverified
    FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id=i.run_id
    WHERE i.run_id=sqlc.arg(run_id) AND i.state='pending' AND i.shared_work_id IS NULL
      AND NOT EXISTS (SELECT FROM live e WHERE r.kind IN ('web.http','web.tls')
        AND harvest_v2.route_scope_matches(r.provider,i.scope,e.region,e.egress_set)
        AND harvest_v2.equivalent_web_result(r.id,r.kind,i.canonical_source_key,e.region,e.egress_group,
          i.scope->>'egress_region' IS NULL AND i.scope->>'egress_set' IS NULL))
)
SELECT groups::text[],count(*) AS work_count,count(*) FILTER (WHERE unverified AND cardinality(groups)>0) AS unknown_count FROM requirements GROUP BY groups;

-- name: EquivalentWebResult :one
SELECT harvest_v2.equivalent_web_result(sqlc.arg(run_id)::uuid,sqlc.arg(kind)::text,sqlc.arg(source_key)::text,
    sqlc.arg(region)::text,sqlc.arg(egress_group)::text,sqlc.arg(automatic)::boolean)::boolean;
