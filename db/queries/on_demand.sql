-- name: LockCollectionWorkIdentity :exec
SELECT pg_advisory_xact_lock(hashtextextended('harvest.v2.work:' || sqlc.arg(kind)::text, 0));

-- name: LockCollectionRequestOwner :one
SELECT id FROM harvest_v2.product_sources WHERE id = $1 AND enabled AND revoked_at IS NULL FOR NO KEY UPDATE;

-- name: RecentCollectionRequestCount :one
SELECT count(*) FROM harvest_v2.collection_requests
WHERE product_source_id = $1 AND created_at > clock_timestamp() - interval '1 hour';

-- name: NewCollectionRequest :exec
INSERT INTO harvest_v2.collection_requests (id, product_source_id, execution, expires_at)
VALUES ($1, $2, $3, $4);

-- name: ProductCollectionRequest :one
SELECT * FROM harvest_v2.collection_requests
WHERE id = $1 AND product_source_id = $2 AND expires_at > clock_timestamp();

-- name: CollectionPlanScopes :one
SELECT scopes FROM harvest_v2.collection_plans WHERE provider = $1 AND kind = $2;

-- name: CollectionRequestMember :one
SELECT EXISTS (SELECT FROM harvest_v2.source_members WHERE product_source_id = $1 AND canonical_source_key = $2);

-- name: SteamCollectionProgress :many
-- A retry replaces only the requested kind. Keep the other unfinished and
-- failed runs visible. A shared history page continues in the original run.
WITH latest AS (
    SELECT DISTINCT ON (m.canonical_source_key, r.kind, (r.execution='backfill'))
        m.canonical_source_key, m.added_version, req.id AS request_id, r.id AS run_id,
        r.kind, (r.execution='backfill') AS history
    FROM harvest_v2.collection_requests req
    JOIN harvest_v2.collection_request_runs link ON link.request_id=req.id
    JOIN harvest_v2.collection_runs r ON r.id=link.run_id
    JOIN harvest_v2.run_sources src ON src.run_id=r.id AND src.product_source_id=req.product_source_id
    JOIN harvest_v2.source_members m ON m.product_source_id=req.product_source_id AND m.canonical_source_key=src.canonical_source_key
    WHERE req.product_source_id=sqlc.arg(owner) AND req.execution IN ('manual','initial')
      AND req.expires_at>statement_timestamp() AND r.provider='steam'
      AND m.canonical_source_key=ANY(sqlc.arg(keys)::text[])
    ORDER BY m.canonical_source_key, r.kind, (r.execution='backfill'), req.created_at DESC, req.id DESC
), work AS (
    SELECT l.*, i.state, i.reason, i.result_position, i.finished_at
    FROM latest l JOIN harvest_v2.run_items i ON i.run_id=l.run_id
        AND i.canonical_source_key=l.canonical_source_key AND i.shared_work_id IS NULL
    UNION ALL
    SELECT l.*, page.state, page.reason, page.result_position, page.finished_at
    FROM latest l JOIN harvest_v2.run_items i ON i.run_id=l.run_id AND i.canonical_source_key=l.canonical_source_key
    JOIN harvest_v2.run_items original ON original.id=i.shared_work_id
    JOIN harvest_v2.run_items page ON page.run_id=original.run_id AND page.canonical_source_key=i.canonical_source_key
        AND (page.id=original.id OR (l.kind='steam.events' AND page.scope->>'language'=i.scope->>'language'))
)
SELECT w.canonical_source_key, w.added_version, w.request_id, w.kind, w.history::boolean AS history,
    CASE WHEN bool_or(w.state='leased') THEN 'running'
         WHEN bool_or(w.state='pending') THEN 'pending'
         WHEN bool_and(w.state='completed') THEN 'completed' ELSE 'failed' END::text AS state,
    coalesce(max(w.reason) FILTER (WHERE w.state <> 'completed'),'')::text AS reason,
    coalesce(max(w.result_position),0)::bigint AS result_position,
    coalesce(max(w.finished_at), 'epoch'::timestamptz)::timestamptz AS finished_at
FROM work w GROUP BY w.canonical_source_key,w.added_version,w.request_id,w.kind,w.history
ORDER BY w.canonical_source_key,w.kind,w.history;

-- name: CollectionRequestMembers :many
SELECT canonical_source_key, initial_version, initial_contract, initial_request_id
FROM harvest_v2.source_members
WHERE product_source_id = $1 AND canonical_source_key = ANY(sqlc.arg(keys)::text[])
ORDER BY canonical_source_key;

-- name: MarkInitialCoverage :exec
UPDATE harvest_v2.source_members m
SET initial_version = v.version, initial_contract = sqlc.arg(contract), initial_request_id = sqlc.arg(request_id)
FROM (SELECT unnest(sqlc.arg(keys)::text[]) AS key, unnest(sqlc.arg(versions)::bigint[]) AS version) v
WHERE m.product_source_id = sqlc.arg(owner) AND m.canonical_source_key = v.key;

-- name: AddCollectionRequestRun :exec
INSERT INTO harvest_v2.collection_request_runs (request_id, run_id) VALUES ($1, $2);

-- name: AddCollectionRequestSources :exec
INSERT INTO harvest_v2.run_sources (run_id, canonical_source_key, product_source_id)
SELECT sqlc.arg(run_id)::uuid, unnest(sqlc.arg(keys)::text[]), sqlc.arg(owner)::uuid ON CONFLICT DO NOTHING;

-- name: AddSharedWorkOwners :exec
INSERT INTO harvest_v2.run_sources (run_id, canonical_source_key, product_source_id)
SELECT original.run_id, original.canonical_source_key, src.product_source_id
FROM harvest_v2.run_items i JOIN harvest_v2.run_items original ON original.id = i.shared_work_id
JOIN harvest_v2.run_sources src ON src.run_id = i.run_id AND src.canonical_source_key = i.canonical_source_key
WHERE i.run_id = $1 AND original.state IN ('pending', 'leased')
ON CONFLICT DO NOTHING;

-- name: MatchCollectionRequestWork :exec
WITH matched AS (
    SELECT i.id, m.id AS original_id, m.state, m.reason, m.finished_at
    FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id = i.run_id
    CROSS JOIN LATERAL (
        SELECT other.id, other.state, other.reason, other.finished_at
        FROM harvest_v2.run_items other JOIN harvest_v2.collection_runs o ON o.id = other.run_id
        WHERE other.canonical_source_key = i.canonical_source_key
            AND (r.kind = 'steam.players' OR other.scope_key = i.scope_key
                OR (r.provider='steam' AND other.scope - 'egress_region' - 'egress_set' = i.scope - 'egress_region' - 'egress_set')
                OR (r.kind='web.http' AND other.state='completed' AND i.scope->>'egress_region' IS NULL AND i.scope->>'egress_set' IS NULL
                    AND other.scope - 'egress_region' - 'egress_set'=i.scope))
            AND other.shared_work_id IS NULL
            AND o.kind = r.kind AND o.id <> r.id
            AND (r.kind <> 'steam.players' OR o.window_start = r.window_start)
            AND (
                (other.state IN ('pending', 'leased') AND o.state = 'running' AND o.window_end > clock_timestamp()
                    AND (r.plan_id IS NULL OR o.plan_id IS NULL))
                OR (other.state = 'completed'
                    AND (r.provider <> 'steam' OR r.kind='steam.players' OR EXISTS (
                        SELECT FROM harvest_v2.network_grants g WHERE g.work_id=other.id AND g.egress_set='INTL' AND g.used>0))
                    AND (
                    r.kind = 'steam.players'
                    OR (o.plan_id IS NULL AND r.plan_id IS NOT NULL AND other.finished_at >= r.window_start)
                    OR (r.plan_id IS NULL AND NOT sqlc.arg(refresh)::boolean
                        AND other.finished_at > clock_timestamp() - interval '6 hours')
                ))
            )
        ORDER BY (other.state = 'completed') DESC, other.finished_at DESC NULLS LAST, other.id
        LIMIT 1
    ) m
    WHERE i.run_id = sqlc.arg(run_id)::uuid AND i.state = 'pending' AND i.shared_work_id IS NULL
)
UPDATE harvest_v2.run_items i
SET shared_work_id = m.original_id,
    state = CASE WHEN m.state = 'completed' THEN m.state ELSE i.state END,
    reason = CASE WHEN m.state = 'completed' THEN m.reason ELSE i.reason END,
    finished_at = CASE WHEN m.state = 'completed' THEN m.finished_at ELSE i.finished_at END
FROM matched m WHERE i.id = m.id;

-- name: PrioritizeRequestedWork :exec
UPDATE harvest_v2.run_items original SET requested_at = coalesce(original.requested_at, clock_timestamp())
WHERE original.state IN ('pending','leased') AND original.id IN (
    SELECT shared_work_id FROM harvest_v2.run_items WHERE run_items.run_id = sqlc.arg(run_id)::uuid AND shared_work_id IS NOT NULL
);

-- name: ResolveSharedCollectionWork :exec
WITH available AS (
    SELECT i.id, o.state, o.reason, o.finished_at
    FROM harvest_v2.run_items i JOIN harvest_v2.run_items o ON o.id = i.shared_work_id
    WHERE i.state = 'pending' AND o.state IN ('completed', 'partial', 'failed', 'expired', 'cancelled')
    ORDER BY i.id LIMIT 256 FOR UPDATE OF i SKIP LOCKED
)
UPDATE harvest_v2.run_items i SET state = a.state, reason = a.reason, finished_at = a.finished_at
FROM available a WHERE i.id = a.id;

-- name: ProductCollectionRequestItems :many
SELECT i.id, r.id AS run_id, r.kind, i.canonical_source_key, i.scope, (i.shared_work_id IS NOT NULL)::boolean AS reused,
    CASE WHEN coalesce(o.state, i.state) = 'leased' AND coalesce(o.lease_until, i.lease_until) <= clock_timestamp() THEN 'pending'
        WHEN i.state = 'pending' AND o.state IS NOT NULL THEN o.state ELSE i.state END::text AS state,
    CASE WHEN i.state='pending' AND coalesce(o.state,i.state)='pending'
              AND coalesce(o.available_at,i.available_at)>statement_timestamp() THEN 'retry_delay'
         ELSE coalesce(i.reason, o.reason, '') END::text AS reason,
    coalesce(i.started_at, o.started_at) AS started_at,
    coalesce(i.finished_at, o.finished_at) AS finished_at,
    coalesce(g.worker_id,'')::text AS worker, coalesce(g.egress_group,'')::text AS egress_group,
    coalesce(g.region,'')::text AS actual_region, coalesce(g.egress_set,'')::text AS actual_set,
    coalesce(g.failure_stage,'')::text AS failure_stage,
    EXISTS (SELECT FROM harvest_v2.network_grants prior WHERE prior.work_id=coalesce(o.id,i.id) AND prior.reassigned) AS redispatched
FROM harvest_v2.collection_request_runs link JOIN harvest_v2.collection_runs r ON r.id = link.run_id
JOIN harvest_v2.run_items i ON i.run_id = r.id LEFT JOIN harvest_v2.run_items o ON o.id = i.shared_work_id
LEFT JOIN LATERAL (
    SELECT ng.worker_id,ng.egress_group,ng.region,ng.egress_set,ng.failure_stage
    FROM harvest_v2.network_grants ng WHERE ng.work_id=coalesce(o.id,i.id)
    ORDER BY ng.generation DESC LIMIT 1
) g ON true
WHERE link.request_id = $1
ORDER BY r.kind, i.canonical_source_key, i.scope_key;

-- name: CollectionPrefillResults :many
SELECT DISTINCT ON (r.section, r.condition_key) r.section, r.condition_key, r.observed_at, c.data
FROM harvest_v2.collection_request_runs link
JOIN harvest_v2.collection_runs run ON run.id = link.run_id
JOIN harvest_v2.run_items i ON i.run_id = run.id
LEFT JOIN harvest_v2.run_items o ON o.id = i.shared_work_id
JOIN harvest_v2.current_results r ON r.provider = run.provider AND r.source_key = i.canonical_source_key
JOIN harvest_v2.result_contents c ON c.provider = r.provider AND c.content_hash = r.content_hash
WHERE link.request_id = sqlc.arg(request_id) AND i.canonical_source_key = sqlc.arg(source_key)
    AND coalesce(o.state, i.state) IN ('completed', 'partial')
    AND r.observed_at >= coalesce(o.started_at, i.started_at)
    AND (run.kind = 'steam.details' AND r.section IN ('details', 'rich_details', 'media', 'price')
        OR run.kind = 'steam.links' AND r.section = 'store_links'
        OR run.kind = 'web.http' AND r.section IN ('http', 'html'))
    AND (i.scope->>'language' IS NULL OR r.condition_key::jsonb->>'language' = i.scope->>'language')
    AND (i.scope->>'market' IS NULL OR r.condition_key::jsonb->>'market' = i.scope->>'market')
    AND (i.scope->>'egress_region' IS NULL OR upper(r.egress_region) = i.scope->>'egress_region')
ORDER BY r.section, r.condition_key, r.observed_at DESC;

-- name: PruneCollectionRequests :execrows
WITH expired AS (
    SELECT id FROM harvest_v2.collection_requests WHERE expires_at <= clock_timestamp()
    ORDER BY expires_at LIMIT 256 FOR UPDATE SKIP LOCKED
)
DELETE FROM harvest_v2.collection_requests r USING expired e WHERE r.id = e.id;

-- name: MarkCollectionBudgetWait :exec
UPDATE harvest_v2.run_items SET reason = 'waiting_budget_or_node'
WHERE id = $1 AND state = 'pending' AND reason IS DISTINCT FROM 'waiting_budget_or_node';

-- name: CollectionRouteStatus :one
WITH configured AS (
    SELECT n.id, n.egress_group, p.requests, a.requests AS account_requests,a.daily_limit,
           w.online_until > statement_timestamp() AS online,
           greatest(p.cooldown_until,a.cooldown_until) > statement_timestamp() AS cooling
    FROM harvest_v2.network_nodes n
    JOIN harvest_v2.network_workers w ON w.id=n.worker_id AND w.enabled
    JOIN harvest_v2.network_policies p ON p.egress_group=n.egress_group AND p.enabled AND p.class=sqlc.arg(request_class)::text
    LEFT JOIN harvest_v2.network_accounts a ON a.id=p.account_id
    WHERE n.enabled AND (p.account_id IS NULL OR a.enabled)
      AND (sqlc.arg(region)::text='' OR n.region=sqlc.arg(region)::text)
      AND (sqlc.arg(egress_set)::text='' OR n.egress_set=sqlc.arg(egress_set)::text)
)
SELECT (CASE
    WHEN EXISTS (SELECT FROM harvest_v2.network_ready_routes r JOIN configured c ON r.node_id=c.id
        WHERE r.class=sqlc.arg(request_class)::text AND r.requests_left>=sqlc.arg(request_count)::integer) THEN ''
    WHEN NOT EXISTS (SELECT FROM configured) THEN 'no_eligible_egress'
    WHEN NOT EXISTS (SELECT FROM configured WHERE requests>=sqlc.arg(request_count)::integer AND
        (coalesce(account_requests,0)=0 OR account_requests>=sqlc.arg(request_count)::integer) AND
        (coalesce(daily_limit,0)=0 OR daily_limit>=sqlc.arg(request_count)::integer)) THEN 'policy_budget_too_small'
    WHEN NOT EXISTS (SELECT FROM configured WHERE online) THEN 'waiting_worker'
    WHEN NOT EXISTS (SELECT FROM configured WHERE online AND cooling IS NOT TRUE) THEN 'waiting_cooldown'
    WHEN EXISTS (SELECT FROM harvest_v2.network_ready_routes r JOIN configured c ON r.node_id=c.id
        WHERE r.class=sqlc.arg(request_class)::text) THEN 'waiting_budget'
    WHEN EXISTS (
        SELECT FROM configured c JOIN harvest_v2.network_grants g ON g.egress_group=c.egress_group
        JOIN harvest_v2.run_items i ON i.id=g.work_id JOIN harvest_v2.collection_runs run ON run.id=i.run_id
        WHERE g.class=sqlc.arg(request_class)::text AND g.settled_at IS NULL AND g.expires_at>statement_timestamp()
          AND run.execution='backfill'
    ) THEN 'waiting_backfill'
    ELSE 'waiting_budget_or_node'
END)::text AS reason;
