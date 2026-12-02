-- name: LockWorkReceiptFence :one
SELECT i.id, i.canonical_source_key, i.scope, i.state, i.lease_id, i.lease_owner, i.lease_generation,
    i.started_at, i.lease_until, i.attempt_limit, i.prior_partial, r.provider, r.kind, r.window_start, r.window_end,
    coalesce(i.lease_until > clock_timestamp(), false)::boolean AS lease_valid
FROM harvest_v2.run_items i JOIN harvest_v2.collection_runs r ON r.id = i.run_id
WHERE i.id = $1 FOR UPDATE OF i;

-- name: GetWorkReceipt :one
SELECT * FROM harvest_v2.work_receipts WHERE work_id = $1 AND lease_generation = $2;

-- name: SaveWorkReceipt :one
INSERT INTO harvest_v2.work_receipts (work_id, lease_generation, lease_id, lease_owner, digest, work_state, result_state)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;
