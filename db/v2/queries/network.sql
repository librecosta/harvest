-- name: CreateNetworkWorker :one
INSERT INTO harvest_v2.network_workers (id, max_slots, enabled) VALUES ($1, $2, $3) RETURNING *;

-- name: UpdateNetworkWorker :one
UPDATE harvest_v2.network_workers SET max_slots = $2, enabled = $3, revision = revision + 1
WHERE id = $1 AND revision = $4 RETURNING *;

-- name: ListNetworkWorkers :many
SELECT * FROM harvest_v2.network_workers ORDER BY id;

-- name: LockNetworkWorker :one
SELECT * FROM harvest_v2.network_workers WHERE id = $1 FOR UPDATE;

-- name: SaveNetworkHeartbeat :one
UPDATE harvest_v2.network_workers SET boot_id = $2, online_until = $3, advertisements = $4
WHERE id = $1 RETURNING *;

-- name: CreateNetworkNode :one
INSERT INTO harvest_v2.network_nodes (id, worker_id, profile, path_id, region, egress_group, enabled, egress_set)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING *;

-- name: UpdateNetworkNode :one
UPDATE harvest_v2.network_nodes SET worker_id = $2, profile = $3, path_id = $4, region = $5,
    egress_group = $6, enabled = $7, egress_set = $9, revision = revision + 1 WHERE id = $1 AND revision = $8 RETURNING *;

-- name: ListNetworkNodes :many
SELECT * FROM harvest_v2.network_nodes ORDER BY worker_id, egress_group, id;

-- name: ListWorkerNetworkNodes :many
SELECT * FROM harvest_v2.network_nodes WHERE worker_id = $1 AND enabled ORDER BY egress_group, id;

-- name: LockNetworkNode :one
SELECT * FROM harvest_v2.network_nodes WHERE id = $1 FOR SHARE;

-- name: CreateNetworkAccount :one
INSERT INTO harvest_v2.network_accounts (id, window_seconds, requests, daily_limit, enabled)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: UpdateNetworkAccount :one
UPDATE harvest_v2.network_accounts SET window_seconds = $2, requests = $3, daily_limit = $4, enabled = $5, revision = revision + 1
WHERE id = $1 AND revision = $6 RETURNING *;

-- name: ListNetworkAccounts :many
SELECT * FROM harvest_v2.network_accounts ORDER BY id;

-- name: LockNetworkAccount :one
SELECT * FROM harvest_v2.network_accounts WHERE id = $1 FOR UPDATE;

-- name: CreateNetworkPolicy :one
INSERT INTO harvest_v2.network_policies (egress_group, class, window_seconds, requests, burst, concurrency,
    timeout_seconds, max_attempts, retry_seconds, cooldown_seconds, account_id, enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING *;

-- name: UpdateNetworkPolicy :one
UPDATE harvest_v2.network_policies SET window_seconds = $3, requests = $4, burst = $5, concurrency = $6,
    timeout_seconds = $7, max_attempts = $8, retry_seconds = $9, cooldown_seconds = $10, account_id = $11,
    enabled = $12, revision = revision + 1 WHERE egress_group = $1 AND class = $2 AND revision = $13 RETURNING *;

-- name: ListNetworkPolicies :many
SELECT * FROM harvest_v2.network_policies ORDER BY egress_group, class;

-- name: ListWorkerNetworkPolicies :many
SELECT * FROM harvest_v2.network_policies WHERE egress_group = ANY($1::text[]) AND enabled ORDER BY egress_group, class;

-- name: LockNetworkPolicy :one
SELECT * FROM harvest_v2.network_policies WHERE egress_group = $1 AND class = $2 FOR UPDATE;

-- name: ApplyNetworkPolicyCooldown :exec
UPDATE harvest_v2.network_policies SET cooldown_until = greatest(cooldown_until, sqlc.arg(until)::timestamptz)
WHERE egress_group = $1 AND class = $2;

-- name: ApplyNetworkAccountCooldown :exec
UPDATE harvest_v2.network_accounts SET cooldown_until = greatest(cooldown_until, sqlc.arg(until)::timestamptz)
WHERE id = $1;

-- name: AcquireNetworkGroup :one
INSERT INTO harvest_v2.network_group_leases (egress_group, worker_id, boot_id, expires_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (egress_group) DO UPDATE SET worker_id = EXCLUDED.worker_id, boot_id = EXCLUDED.boot_id, expires_at = EXCLUDED.expires_at
WHERE harvest_v2.network_group_leases.expires_at <= clock_timestamp()
    OR (harvest_v2.network_group_leases.worker_id = EXCLUDED.worker_id AND harvest_v2.network_group_leases.boot_id = EXCLUDED.boot_id)
RETURNING *;

-- name: LockNetworkGroup :one
SELECT * FROM harvest_v2.network_group_leases WHERE egress_group = $1 FOR UPDATE;

-- name: ListActiveWorkerNetworkGrants :many
SELECT g.id, g.work_id, g.lease_id, g.generation, g.node_id
FROM harvest_v2.network_grants g
JOIN harvest_v2.run_items i ON i.id = g.work_id AND i.state = 'leased' AND i.lease_id = g.lease_id
    AND i.lease_generation = g.generation AND i.lease_until > clock_timestamp()
JOIN harvest_v2.network_nodes n ON n.id = g.node_id AND n.enabled AND n.worker_id = g.worker_id
    AND n.region = g.region AND n.egress_group = g.egress_group
    AND n.profile = g.advertisement->>'profile' AND n.path_id = g.advertisement->>'id'
JOIN harvest_v2.network_policies p ON p.egress_group = g.egress_group AND p.class = g.class AND p.enabled
    AND p.revision = (g.policy->>'revision')::bigint AND (p.cooldown_until IS NULL OR p.cooldown_until <= clock_timestamp())
LEFT JOIN harvest_v2.network_accounts a ON a.id = g.account_id
WHERE g.worker_id = $1 AND g.boot_id = $2 AND g.settled_at IS NULL AND g.expires_at > clock_timestamp()
    AND (a.id IS NULL OR (a.enabled AND (a.cooldown_until IS NULL OR a.cooldown_until <= clock_timestamp())))
    AND EXISTS (SELECT 1 FROM harvest_v2.run_sources s JOIN harvest_v2.product_sources p ON p.id = s.product_source_id
        WHERE s.run_id = i.run_id AND s.canonical_source_key = i.canonical_source_key AND p.revoked_at IS NULL)
ORDER BY g.id LIMIT 64;

-- name: NetworkWorkerSlots :one
SELECT coalesce(sum(slots), 0)::bigint FROM harvest_v2.network_grants
WHERE worker_id = $1 AND settled_at IS NULL AND expires_at > sqlc.arg(as_of)::timestamptz;

-- name: NetworkNodeSlots :one
SELECT coalesce(sum(slots), 0)::bigint FROM harvest_v2.network_grants
WHERE node_id = $1 AND settled_at IS NULL AND expires_at > sqlc.arg(as_of)::timestamptz;

-- name: NetworkGroupUsage :one
SELECT coalesce(sum(requests - coalesce(unused, 0)) FILTER (WHERE reserved_at >= sqlc.arg(window_start)::timestamptz), 0)::bigint AS booked,
    coalesce(sum(slots) FILTER (WHERE settled_at IS NULL AND expires_at > sqlc.arg(as_of)::timestamptz), 0)::bigint AS active
FROM harvest_v2.network_grants WHERE egress_group = $1 AND class = $2 AND
    (reserved_at >= sqlc.arg(window_start)::timestamptz OR settled_at IS NULL AND expires_at > sqlc.arg(as_of)::timestamptz);

-- name: NetworkAccountUsage :one
SELECT coalesce(sum(requests - coalesce(unused, 0)), 0)::bigint FROM harvest_v2.network_grants
WHERE account_id = $1 AND reserved_at >= sqlc.arg(window_start)::timestamptz;

-- name: NetworkAverageLatency :one
SELECT coalesce(sum(latency_millis) / nullif(sum(used), 0), 0)::bigint FROM harvest_v2.network_grants
WHERE egress_group = $1 AND class = $2 AND settled_at > sqlc.arg(after)::timestamptz AND latency_millis > 0;

-- name: CreateNetworkGrant :one
INSERT INTO harvest_v2.network_grants (id, work_id, lease_id, generation, worker_id, boot_id, node_id, region,
    egress_group, class, account_id, requests, slots, policy, advertisement, reserved_at, expires_at, egress_set, request_until)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19) RETURNING *;

-- name: GetNetworkGrant :one
SELECT * FROM harvest_v2.network_grants WHERE id = $1;

-- name: LockNetworkGrant :one
SELECT * FROM harvest_v2.network_grants WHERE id = $1 FOR UPDATE;

-- name: FinishNetworkGrant :one
UPDATE harvest_v2.network_grants SET settled_at = clock_timestamp(), used = $2, unused = $3, retry_after_seconds = $4, latency_millis = $5,
    diagnostics = $6
WHERE id = $1 AND settled_at IS NULL RETURNING *;

-- name: ListLiveNetworkNodes :many
SELECT n.id, n.worker_id, n.profile, n.path_id, n.region, n.egress_group, w.max_slots, w.advertisements
FROM harvest_v2.network_nodes n
JOIN harvest_v2.network_workers w ON w.id = n.worker_id AND w.enabled AND w.online_until > sqlc.arg(as_of)::timestamptz
JOIN harvest_v2.network_group_leases g ON g.egress_group = n.egress_group AND g.worker_id = w.id
    AND g.boot_id = w.boot_id AND g.expires_at > sqlc.arg(as_of)::timestamptz
WHERE n.enabled AND (cardinality(sqlc.arg(regions)::text[]) = 0 OR n.region = ANY(sqlc.arg(regions)::text[]))
ORDER BY n.worker_id, n.egress_group, n.id;

-- name: PruneNetworkGrants :execrows
WITH batch AS (
    SELECT g.id FROM harvest_v2.network_grants g
    WHERE g.expires_at < clock_timestamp() - sqlc.arg(retention_seconds)::integer * interval '1 second'
      AND NOT EXISTS (SELECT 1 FROM harvest_v2.run_items i
          WHERE i.id = g.work_id AND i.state = 'leased' AND i.lease_until > clock_timestamp())
    ORDER BY g.expires_at, g.id LIMIT 256 FOR UPDATE OF g SKIP LOCKED
)
DELETE FROM harvest_v2.network_grants g USING batch WHERE g.id = batch.id;

-- name: PruneNetworkGroups :execrows
WITH batch AS (
    SELECT g.egress_group FROM harvest_v2.network_group_leases g
    WHERE g.expires_at < clock_timestamp() - interval '2 days'
      AND NOT EXISTS (SELECT 1 FROM harvest_v2.network_nodes n WHERE n.egress_group = g.egress_group AND n.enabled)
    ORDER BY g.expires_at, g.egress_group LIMIT 128 FOR UPDATE OF g SKIP LOCKED
)
DELETE FROM harvest_v2.network_group_leases g USING batch WHERE g.egress_group = batch.egress_group;
