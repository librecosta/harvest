-- name: InsertProductSource :one
INSERT INTO harvest_v2.product_sources (id, product_key, provider, endpoint, credential_ref, enabled)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: ListProductSources :many
SELECT * FROM harvest_v2.product_sources
ORDER BY product_key, provider, id;

-- name: GetProductSource :one
SELECT * FROM harvest_v2.product_sources
WHERE id = $1;

-- name: UpdateProductSource :one
UPDATE harvest_v2.product_sources
SET endpoint = sqlc.arg(endpoint), credential_ref = sqlc.arg(credential_ref), enabled = sqlc.arg(enabled), revision = revision + 1
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(revision) AND revoked_at IS NULL
RETURNING *;

-- name: RevokeProductSource :one
UPDATE harvest_v2.product_sources
SET enabled = false, revoked_at = clock_timestamp(), revision = revision + 1
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(revision) AND revoked_at IS NULL
RETURNING *;

-- name: ListActiveProductSources :many
SELECT * FROM harvest_v2.product_sources
WHERE provider = $1 AND enabled AND revoked_at IS NULL
ORDER BY id;

-- name: LockProductSourceForSync :one
SELECT * FROM harvest_v2.product_sources
WHERE id = $1 AND enabled AND revoked_at IS NULL
FOR UPDATE;

-- name: RemoveMissingSourceMembers :execrows
DELETE FROM harvest_v2.source_members
WHERE product_source_id = sqlc.arg(source_id)
  AND NOT (canonical_source_key = ANY (sqlc.arg(keys)::text[]));

-- name: AddSourceMembers :execrows
INSERT INTO harvest_v2.source_members (product_source_id, canonical_source_key, added_version, dns_key, rdap_key)
SELECT sqlc.arg(source_id)::uuid, member.key, sqlc.arg(added_version)::bigint,
    nullif((sqlc.arg(dns_keys)::text[])[member.ordinality], ''),
    nullif((sqlc.arg(rdap_keys)::text[])[member.ordinality], '')
FROM unnest(sqlc.arg(keys)::text[]) WITH ORDINALITY AS member(key, ordinality)
ON CONFLICT (product_source_id, canonical_source_key) DO UPDATE SET
    dns_key = EXCLUDED.dns_key, rdap_key = EXCLUDED.rdap_key
WHERE (source_members.dns_key, source_members.rdap_key) IS DISTINCT FROM (EXCLUDED.dns_key, EXCLUDED.rdap_key);

-- name: RecordProductSourceSyncSuccess :exec
UPDATE harvest_v2.product_sources
SET member_version = member_version + sqlc.arg(member_version_delta)::bigint,
    last_removal_version = CASE WHEN sqlc.arg(removed)::boolean THEN member_version + 1 ELSE last_removal_version END,
    member_count = sqlc.arg(member_count),
    last_sync_at = statement_timestamp(), last_success_at = statement_timestamp(),
    last_sync_result = 'ok', sync_version = sync_version + 1
WHERE id = sqlc.arg(id);

-- name: RecordProductSourceSyncFailure :exec
UPDATE harvest_v2.product_sources
SET last_sync_at = statement_timestamp(), last_sync_result = sqlc.arg(result), sync_version = sync_version + 1
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(revision) AND sync_version = sqlc.arg(sync_version)
  AND enabled AND revoked_at IS NULL;

-- name: ProductSourceCoverage :many
SELECT p.provider, count(DISTINCT p.id) AS active_registrations,
    count(m.canonical_source_key) AS member_count,
    count(DISTINCT m.canonical_source_key) AS distinct_source_count
FROM harvest_v2.product_sources p
LEFT JOIN harvest_v2.source_members m ON m.product_source_id = p.id
WHERE p.enabled AND p.revoked_at IS NULL
GROUP BY p.provider ORDER BY p.provider;
