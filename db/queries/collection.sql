-- name: CollectionClock :one
SELECT clock_timestamp()::timestamptz;

-- name: CreateCollectionPlan :one
INSERT INTO harvest_v2.collection_plans (id, provider, kind, enabled, schedule, scopes, next_slot_at)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: UpdateCollectionPlan :one
UPDATE harvest_v2.collection_plans SET enabled = $3, schedule = $4, scopes = $5,
    next_slot_at = $6, revision = revision + 1, updated_at = clock_timestamp()
WHERE id = $1 AND revision = $2 RETURNING *;

-- name: ListCollectionPlans :many
SELECT * FROM harvest_v2.collection_plans ORDER BY provider, kind;

-- name: LockCollectionPlan :one
SELECT * FROM harvest_v2.collection_plans WHERE id = $1 FOR UPDATE;

-- name: NextDueCollectionPlan :one
SELECT * FROM harvest_v2.collection_plans WHERE enabled AND next_slot_at <= clock_timestamp()
ORDER BY next_slot_at, id LIMIT 1 FOR UPDATE SKIP LOCKED;

-- name: AdvanceCollectionPlan :exec
UPDATE harvest_v2.collection_plans SET next_slot_at = $2,
    last_missed_at = coalesce(sqlc.narg(last_missed_at)::timestamptz, last_missed_at)
WHERE id = $1;

-- name: ActiveCollectionRun :one
SELECT * FROM harvest_v2.collection_runs WHERE plan_id = sqlc.arg(plan_id)::uuid AND state <> 'finished';

-- name: CollectionRunAtSlot :one
SELECT * FROM harvest_v2.collection_runs WHERE plan_id = sqlc.arg(plan_id)::uuid AND slot_at = sqlc.narg(slot_at)::timestamptz;

-- name: CreateCollectionRun :one
INSERT INTO harvest_v2.collection_runs (id, plan_id, provider, kind, plan_revision, scopes, slot_at, window_start, window_end, execution)
VALUES (sqlc.arg(id), sqlc.narg(plan_id), sqlc.arg(provider), sqlc.arg(kind), sqlc.narg(plan_revision), sqlc.arg(scopes), sqlc.narg(slot_at), sqlc.arg(window_start), sqlc.arg(window_end), sqlc.arg(execution)) RETURNING *;

-- name: GetCollectionRun :one
SELECT * FROM harvest_v2.collection_runs WHERE id = $1;

-- name: ListRunHistory :many
WITH page AS MATERIALIZED (
    SELECT id FROM harvest_v2.collection_runs
    WHERE (sqlc.narg(plan_id)::uuid IS NULL OR plan_id = sqlc.narg(plan_id)::uuid)
      AND (NOT sqlc.arg(on_demand)::boolean OR plan_id IS NULL)
      AND (sqlc.narg(kind)::text IS NULL OR kind = sqlc.narg(kind)::text)
      AND (sqlc.narg(execution)::text IS NULL OR execution = sqlc.narg(execution)::text)
      AND (sqlc.narg(created_from)::timestamptz IS NULL OR created_at >= sqlc.narg(created_from)::timestamptz)
      AND (sqlc.narg(cursor_time)::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg(cursor_time)::timestamptz, sqlc.narg(cursor_id)::uuid))
      AND CASE sqlc.arg(view)::text
            WHEN 'active' THEN state <> 'finished'
            WHEN 'attention' THEN result IN ('partial', 'failed')
            ELSE true
          END
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg(page_limit)
)
SELECT sqlc.embed(r),
    coalesce(progress.completed, r.completed_count)::bigint AS completed,
    coalesce(progress.partial, r.partial_count)::bigint AS partial,
    coalesce(progress.failed, r.failed_count)::bigint AS failed,
    coalesce(progress.expired, r.expired_count)::bigint AS expired,
    coalesce(progress.cancelled, r.cancelled_count)::bigint AS cancelled
FROM page JOIN harvest_v2.collection_runs r ON r.id = page.id
LEFT JOIN LATERAL (
    SELECT count(*) FILTER (WHERE i.state = 'completed') AS completed,
        count(*) FILTER (WHERE i.state = 'partial') AS partial,
        count(*) FILTER (WHERE i.state = 'failed') AS failed,
        count(*) FILTER (WHERE i.state = 'expired') AS expired,
        count(*) FILTER (WHERE i.state = 'cancelled') AS cancelled
    FROM harvest_v2.run_items i WHERE r.state = 'running' AND i.run_id = r.id
    HAVING r.state = 'running'
) progress ON true
ORDER BY r.created_at DESC, r.id DESC;

-- name: CollectionRunProgress :one
SELECT count(*) FILTER (WHERE state = 'completed') AS completed,
    count(*) FILTER (WHERE state = 'partial') AS partial,
    count(*) FILTER (WHERE state = 'failed') AS failed,
    count(*) FILTER (WHERE state = 'expired') AS expired,
    count(*) FILTER (WHERE state = 'cancelled') AS cancelled
FROM harvest_v2.run_items WHERE run_id = $1;

-- name: CollectionRunReasons :many
WITH statuses AS (
    SELECT i.state,
        CASE WHEN i.state <> 'pending' THEN coalesce(i.reason,'')
             WHEN r.window_end <= statement_timestamp() THEN 'window_closed'
             WHEN original.state='leased' AND original.lease_until > statement_timestamp() THEN 'waiting_shared_work'
             WHEN original.state IN ('completed','partial','failed','expired','cancelled') THEN 'waiting_shared_work'
             WHEN coalesce(original.available_at,i.available_at) > statement_timestamp() THEN 'retry_delay'
             ELSE '' END AS reason,
        CASE WHEN i.state='pending' AND r.provider='web' THEN coalesce(i.scope->>'egress_region','') ELSE '' END AS region,
        CASE WHEN i.state<>'pending' THEN '' WHEN r.provider='steam' THEN 'INTL'
             ELSE coalesce(i.scope->>'egress_set','') END AS egress_set,
        CASE WHEN i.state='pending' THEN greatest(i.available_at,original.available_at) END AS ready_since
    FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id=i.run_id
    LEFT JOIN harvest_v2.run_items original ON original.id=i.shared_work_id
    WHERE i.run_id=$1
)
SELECT state, reason::text, region::text, egress_set::text, count(*) AS count,
    greatest(0,extract(epoch FROM statement_timestamp() - min(ready_since)))::bigint AS wait_seconds
FROM statuses GROUP BY state,reason,region,egress_set ORDER BY state,reason;

-- name: CollectionRunRequests :one
SELECT count(*) AS grants, coalesce(sum(g.used), 0)::bigint AS used,
    coalesce(sum(g.unused), 0)::bigint AS unused,
    count(*) FILTER (WHERE g.settled_at IS NULL) AS unsettled
FROM harvest_v2.run_items i JOIN harvest_v2.network_grants g ON g.work_id = coalesce(i.shared_work_id,i.id)
WHERE i.run_id = $1;

-- name: PreparingCollectionRuns :many
SELECT id, provider, kind FROM harvest_v2.collection_runs
WHERE state = 'preparing' AND window_end > clock_timestamp()
ORDER BY window_end, id LIMIT 32;

-- name: LockCollectionRun :one
SELECT * FROM harvest_v2.collection_runs WHERE id = $1 FOR UPDATE;

-- name: FreezeCollectionSources :exec
INSERT INTO harvest_v2.run_sources (run_id, canonical_source_key, product_source_id)
SELECT DISTINCT sqlc.arg(run_id)::uuid, selected.key, p.id
FROM harvest_v2.product_sources p JOIN harvest_v2.source_members m ON m.product_source_id = p.id
CROSS JOIN LATERAL (SELECT CASE sqlc.arg(kind)::text
    WHEN 'web.dns' THEN m.dns_key
    WHEN 'web.rdap' THEN m.rdap_key
    ELSE m.canonical_source_key END AS key) selected
WHERE p.provider = sqlc.arg(provider)::text AND p.enabled AND p.revoked_at IS NULL
    AND (sqlc.arg(kind)::text <> 'web.tls' OR m.canonical_source_key LIKE 'https://%')
    AND selected.key IS NOT NULL;

-- name: CollectionSourcePage :many
SELECT DISTINCT canonical_source_key FROM harvest_v2.run_sources
WHERE run_id = $1 AND canonical_source_key > $2 ORDER BY canonical_source_key LIMIT 256;

-- name: InsertCollectionWork :exec
INSERT INTO harvest_v2.run_items (id, run_id, canonical_source_key, scope_key, scope, prior_success_at)
SELECT (item::jsonb->>'id')::uuid, sqlc.arg(run_id)::uuid, item::jsonb->>'source_key', item::jsonb->>'scope_key', item::jsonb->'scope',
    (SELECT max(i.finished_at) FROM harvest_v2.run_items i
     JOIN harvest_v2.collection_runs r ON r.id = i.run_id
     WHERE r.plan_id = sqlc.narg(plan_id)::uuid AND i.canonical_source_key = item::jsonb->>'source_key'
        AND i.scope_key = item::jsonb->>'scope_key' AND i.state = 'completed')
FROM unnest(sqlc.arg(items)::text[]) AS rows(item);

-- name: StartCollectionRun :exec
UPDATE harvest_v2.collection_runs SET state = 'running', prepared_at = clock_timestamp(), source_count = $2, work_count = $3
WHERE id = $1 AND state = 'preparing';

-- name: NextCollectionSweep :many
SELECT r.id FROM harvest_v2.collection_runs r
WHERE r.state <> 'finished' AND (r.window_end <= clock_timestamp()
    OR (r.state = 'running' AND NOT EXISTS (
        SELECT 1 FROM harvest_v2.run_items i WHERE i.run_id = r.id AND i.state IN ('pending', 'leased'))))
ORDER BY r.window_end, r.id LIMIT 32;

-- name: ExpireCollectionWork :exec
UPDATE harvest_v2.run_items AS i SET state = 'expired', reason = 'window_closed', finished_at = clock_timestamp()
WHERE i.run_id = $1 AND (i.state = 'pending' OR (i.state = 'leased' AND i.lease_until <= clock_timestamp()));

-- name: CancelRevokedCollectionWork :exec
UPDATE harvest_v2.run_items AS i SET state = 'cancelled', reason = 'source_revoked', finished_at = clock_timestamp()
WHERE (i.state = 'pending' OR (i.state = 'leased' AND i.lease_until <= clock_timestamp())) AND NOT EXISTS (
    SELECT 1 FROM harvest_v2.run_sources s JOIN harvest_v2.product_sources p ON p.id = s.product_source_id
    WHERE s.run_id = i.run_id AND s.canonical_source_key = i.canonical_source_key AND p.revoked_at IS NULL);

-- name: FinishCollectionRun :exec
WITH tally AS (
    SELECT count(*) FILTER (WHERE state IN ('pending', 'leased')) AS active,
        count(*) FILTER (WHERE state = 'completed') AS completed,
        count(*) FILTER (WHERE state = 'partial') AS partial,
        count(*) FILTER (WHERE state = 'failed') AS failed,
        count(*) FILTER (WHERE state = 'expired') AS expired,
        count(*) FILTER (WHERE state = 'cancelled') AS cancelled
    FROM harvest_v2.run_items WHERE run_id = sqlc.arg(run_id)::uuid
)
UPDATE harvest_v2.collection_runs r SET state = 'finished', finished_at = clock_timestamp(),
    completed_count = tally.completed, partial_count = tally.partial, failed_count = tally.failed,
    expired_count = tally.expired, cancelled_count = tally.cancelled,
    result = CASE WHEN r.state = 'preparing' THEN 'failed'
                  WHEN tally.completed = r.work_count THEN 'completed'
                  WHEN tally.completed + tally.partial > 0 THEN 'partial'
                  WHEN tally.cancelled = r.work_count THEN 'cancelled'
                  ELSE 'failed' END
FROM tally WHERE r.id = sqlc.arg(run_id)::uuid AND r.state <> 'finished' AND tally.active = 0;

-- name: DispatchCapacity :one
SELECT p.dispatch_turn, route.requests_left::bigint AS remaining
FROM harvest_v2.network_ready_routes route
JOIN harvest_v2.network_policies p USING (egress_group, class)
WHERE route.node_id = $1 AND route.class = $2;

-- name: PickCollectionRun :one
WITH eligible AS NOT MATERIALIZED (
    SELECT i.id, i.run_id, i.requested_at FROM harvest_v2.run_items i
    JOIN harvest_v2.collection_runs r ON r.id=i.run_id
    WHERE i.shared_work_id IS NULL AND i.available_at <= statement_timestamp()
        AND (i.state = 'pending' OR (i.state = 'leased' AND i.lease_until <= statement_timestamp()))
        AND (CASE WHEN sqlc.arg(route_group)::text = '' THEN
            (coalesce(i.scope->>'egress_region','') = '' OR i.scope->>'egress_region' = ANY(sqlc.arg(egress_regions)::text[]))
            ELSE harvest_v2.route_scope_matches(r.provider,i.scope,sqlc.arg(route_region)::text,sqlc.arg(route_set)::text) END)
        -- With no alternative group the route comparison is always true.
        -- Evaluate availability once per statement, outside the Work scan.
        AND (NOT EXISTS (SELECT FROM harvest_v2.network_ready_routes alt
                WHERE alt.class = sqlc.arg(route_class)::text AND alt.egress_group <> sqlc.arg(route_group)::text
                  AND alt.requests_left > 0)
             OR harvest_v2.route_allows_work(r.provider,i.canonical_source_key,r.kind,i.scope,sqlc.arg(route_group)::text,sqlc.arg(route_class)::text,i.available_at, coalesce((sqlc.arg(request_limits)::jsonb->>r.kind)::integer,1)))
        AND (r.kind<>'web.http' OR r.plan_id IS NULL OR sqlc.arg(route_group)::text='' OR NOT EXISTS (
            SELECT 1 FROM harvest_v2.run_items o JOIN harvest_v2.network_grants g ON g.work_id=o.id AND g.generation=o.lease_generation
            WHERE o.run_id=i.run_id AND o.id<>i.id AND o.canonical_source_key=i.canonical_source_key
              AND o.state='leased' AND o.lease_until>statement_timestamp() AND g.settled_at IS NULL AND g.expires_at>statement_timestamp()
              AND (i.scope->>'egress_region' IS NULL AND i.scope->>'egress_set' IS NULL
                OR g.egress_group=sqlc.arg(route_group)::text AND g.region=sqlc.arg(route_region)::text)
        ))
        AND (i.attempt_limit IS NULL OR (SELECT count(*) FROM harvest_v2.network_grants g WHERE g.work_id=i.id
             AND (g.used>0 OR g.settled_at IS NULL AND g.expires_at<=statement_timestamp())) < i.attempt_limit)
        AND EXISTS (SELECT 1 FROM harvest_v2.run_sources s JOIN harvest_v2.product_sources p ON p.id = s.product_source_id
            WHERE s.run_id = i.run_id AND s.canonical_source_key = i.canonical_source_key AND p.revoked_at IS NULL)
)
SELECT r.id, r.provider, r.kind, r.window_start, r.window_end, promoted.id AS promoted_id
FROM harvest_v2.collection_runs r
LEFT JOIN LATERAL (
    -- A waiting request promotes only its matching original, never the entire plan.
    SELECT e.id, demand.execution FROM eligible e
    JOIN harvest_v2.run_items alias ON alias.shared_work_id=e.id
    JOIN harvest_v2.collection_runs demand ON demand.id=alias.run_id
    WHERE e.run_id=r.id AND e.requested_at IS NOT NULL AND alias.state='pending'
      AND (demand.execution='prefill' OR (r.provider='steam' AND r.execution='scheduled'
           AND demand.execution IN ('manual','initial') AND r.kind <> 'steam.players'))
      AND demand.state='running' AND demand.window_end>statement_timestamp()
    ORDER BY array_position(sqlc.arg(priority_order)::text[], demand.execution), e.requested_at, e.id LIMIT 1
) priority ON true
LEFT JOIN harvest_v2.run_items promoted ON promoted.id=priority.id
WHERE r.state = 'running' AND r.window_end > statement_timestamp()
    AND (cardinality(sqlc.arg(kinds)::text[]) = 0 OR r.kind = ANY(sqlc.arg(kinds)::text[]))
    -- Keep this probe correlated so it stops at the first eligible item in this Run.
    AND (promoted.id IS NOT NULL OR EXISTS (SELECT FROM eligible e WHERE e.run_id=r.id OFFSET 0))
ORDER BY (r.kind='steam.players' AND r.window_end<=statement_timestamp()+interval '2 minutes') DESC,
    array_position(sqlc.arg(priority_order)::text[], CASE WHEN promoted.id IS NOT NULL THEN priority.execution
        WHEN r.kind='steam.players' THEN 'sampling' ELSE r.execution END),
    coalesce(r.last_claim_at, r.created_at), r.window_end, r.id
LIMIT 1 FOR UPDATE OF r SKIP LOCKED;

-- name: ClaimCollectionWork :many
WITH candidates AS (
    SELECT i.id FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id = i.run_id
    WHERE i.run_id = sqlc.arg(run_id)::uuid AND r.state = 'running' AND r.window_end > clock_timestamp()
        AND (sqlc.narg(promoted_id)::uuid IS NULL OR i.id = sqlc.narg(promoted_id)::uuid)
        AND i.shared_work_id IS NULL AND i.available_at <= clock_timestamp()
        AND (i.state = 'pending' OR (i.state = 'leased' AND i.lease_until <= clock_timestamp()))
        AND (CASE WHEN sqlc.arg(route_group)::text = '' THEN
            (coalesce(i.scope->>'egress_region','') = '' OR i.scope->>'egress_region' = ANY(sqlc.arg(egress_regions)::text[]))
            ELSE harvest_v2.route_scope_matches(r.provider,i.scope,sqlc.arg(route_region)::text,sqlc.arg(route_set)::text) END)
        -- With no alternative group the route comparison is always true.
        -- Evaluate availability once per statement, outside the Work scan.
        AND (NOT EXISTS (SELECT FROM harvest_v2.network_ready_routes alt
                WHERE alt.class = sqlc.arg(route_class)::text AND alt.egress_group <> sqlc.arg(route_group)::text
                  AND alt.requests_left > 0)
             OR harvest_v2.route_allows_work(r.provider,i.canonical_source_key,r.kind,i.scope,sqlc.arg(route_group)::text,sqlc.arg(route_class)::text,i.available_at, coalesce((sqlc.arg(request_limits)::jsonb->>r.kind)::integer,1)))
        AND (r.kind<>'web.http' OR r.plan_id IS NULL OR sqlc.arg(route_group)::text='' OR NOT EXISTS (
            SELECT 1 FROM harvest_v2.run_items o JOIN harvest_v2.network_grants g ON g.work_id=o.id AND g.generation=o.lease_generation
            WHERE o.run_id=i.run_id AND o.id<>i.id AND o.canonical_source_key=i.canonical_source_key
              AND o.state='leased' AND o.lease_until>clock_timestamp() AND g.settled_at IS NULL AND g.expires_at>clock_timestamp()
              AND (i.scope->>'egress_region' IS NULL AND i.scope->>'egress_set' IS NULL
                OR g.egress_group=sqlc.arg(route_group)::text AND g.region=sqlc.arg(route_region)::text)
        ))
        AND (i.attempt_limit IS NULL OR (SELECT count(*) FROM harvest_v2.network_grants g WHERE g.work_id=i.id
             AND (g.used>0 OR g.settled_at IS NULL AND g.expires_at<=clock_timestamp())) < i.attempt_limit)
        AND EXISTS (SELECT 1 FROM harvest_v2.run_sources s JOIN harvest_v2.product_sources p ON p.id = s.product_source_id
            WHERE s.run_id = i.run_id AND s.canonical_source_key = i.canonical_source_key AND p.revoked_at IS NULL)
    ORDER BY (i.requested_at IS NULL AND i.available_at > clock_timestamp() - interval '2 minutes'),
        harvest_v2.source_route_rank(r.provider,i.canonical_source_key,r.kind,i.scope,sqlc.arg(route_group)::text),
        (r.kind='web.http' AND i.scope->>'egress_region' IS NULL AND i.scope->>'egress_set' IS NULL),
        i.prior_success_at NULLS FIRST, i.available_at, i.id LIMIT sqlc.arg(take)::integer FOR UPDATE OF i SKIP LOCKED
)
UPDATE harvest_v2.run_items i SET state = 'leased', lease_id = sqlc.arg(lease_id)::uuid, lease_owner = sqlc.arg(lease_owner)::text,
    lease_generation = i.lease_generation + 1,
    lease_until = least(clock_timestamp() + sqlc.arg(lease_seconds)::integer * interval '1 second', r.window_end + interval '30 seconds'),
    started_at = clock_timestamp(), reason = NULL
FROM candidates c, harvest_v2.collection_runs r WHERE i.id = c.id AND i.run_id = r.id
RETURNING i.*;

-- name: TouchCollectionClaim :exec
UPDATE harvest_v2.collection_runs SET last_claim_at = clock_timestamp() WHERE id = $1;

-- name: RenewCollectionWork :one
UPDATE harvest_v2.run_items i SET lease_until = greatest(i.lease_until,
    least(clock_timestamp() + sqlc.arg(lease_seconds)::integer * interval '1 second', r.window_end + interval '30 seconds'))
FROM harvest_v2.collection_runs r WHERE i.run_id = r.id AND i.id = sqlc.arg(id)::uuid AND i.state = 'leased'
    AND r.state = 'running' AND r.window_end > clock_timestamp()
    AND i.lease_id = sqlc.arg(lease_id)::uuid AND i.lease_owner = sqlc.arg(lease_owner)::text
    AND i.lease_generation = sqlc.arg(lease_generation)::bigint AND i.lease_until > clock_timestamp()
    AND EXISTS (SELECT 1 FROM harvest_v2.run_sources s JOIN harvest_v2.product_sources p ON p.id = s.product_source_id
        WHERE s.run_id = i.run_id AND s.canonical_source_key = i.canonical_source_key AND p.revoked_at IS NULL)
RETURNING i.lease_until;

-- name: LockCollectionWork :one
SELECT i.*, r.provider, r.kind, r.window_start, r.window_end, (i.lease_until > clock_timestamp())::boolean AS lease_valid
FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id = i.run_id
WHERE i.id = $1 FOR UPDATE OF i;

-- name: CompleteCollectionWork :execrows
UPDATE harvest_v2.run_items i SET state = sqlc.arg(next_state)::text,
    -- Recorded after result publication in the same transaction, including empty responses.
    result_position = (SELECT h.position FROM harvest_v2.collection_runs r
        JOIN harvest_v2.result_heads h USING (provider) WHERE r.id=i.run_id AND r.provider='steam'),
    finished_at = CASE WHEN sqlc.arg(next_state)::text = 'pending' THEN NULL ELSE clock_timestamp() END,
    available_at = CASE WHEN sqlc.arg(next_state)::text = 'pending'
        THEN clock_timestamp() + sqlc.arg(retry_seconds)::integer * interval '1 second' ELSE available_at END,
    reason = sqlc.narg(reason)::text, attempts = attempts + sqlc.arg(attempts)::integer
WHERE i.id = sqlc.arg(id)::uuid AND i.state = 'leased' AND i.lease_id = sqlc.arg(lease_id)::uuid
    AND i.lease_owner = sqlc.arg(lease_owner)::text AND i.lease_generation = sqlc.arg(lease_generation)::bigint
    AND i.lease_until > clock_timestamp();
