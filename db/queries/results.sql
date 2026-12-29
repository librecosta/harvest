-- name: ResultAccess :one
SELECT member_version FROM harvest_v2.product_sources
WHERE id = sqlc.arg(source_id) AND provider = sqlc.arg(provider)
  AND revoked_at IS NULL;

-- name: GetResultHead :one
SELECT position, retained_through FROM harvest_v2.result_heads WHERE provider = $1;

-- name: SteamAdditionsOnly :one
SELECT last_removal_version <= sqlc.arg(prior_version)::bigint AS additions_only
FROM harvest_v2.product_sources WHERE id=sqlc.arg(source_id) AND provider='steam' AND revoked_at IS NULL;

-- name: SteamCollectionActive :one
SELECT EXISTS (
    SELECT FROM harvest_v2.collection_requests req
    JOIN harvest_v2.collection_request_runs link ON link.request_id=req.id
    JOIN harvest_v2.collection_runs r ON r.id=link.run_id
    WHERE req.product_source_id=$1 AND req.execution IN ('initial','manual')
      AND req.expires_at>statement_timestamp() AND r.state='running' AND r.window_end>statement_timestamp()
);

-- name: LockResultHead :one
SELECT position, retained_through FROM harvest_v2.result_heads WHERE provider = $1 FOR UPDATE;

-- name: AdvanceResultHead :one
UPDATE harvest_v2.result_heads SET position = position + 1 WHERE provider = $1 RETURNING position;

-- name: SaveResultContent :exec
INSERT INTO harvest_v2.result_contents (provider, content_hash, data)
VALUES ($1, $2, $3) ON CONFLICT DO NOTHING;

-- name: GetCurrentResultIdentity :one
SELECT content_hash, observed_at, position, partial FROM harvest_v2.current_results
WHERE provider = $1 AND source_key = $2 AND section = $3 AND condition_key = $4;

-- name: GetCurrentResultData :one
SELECT c.data FROM harvest_v2.current_results r
JOIN harvest_v2.result_contents c USING (provider, content_hash)
WHERE r.provider = $1 AND r.source_key = $2 AND r.section = $3 AND r.condition_key = $4;

-- name: RecoverResultContent :one
SELECT c.data FROM harvest_v2.result_contents c
WHERE c.provider = sqlc.arg(provider) AND c.content_hash = sqlc.arg(content_hash)
  AND EXISTS (
    SELECT FROM harvest_v2.source_members m
    WHERE m.product_source_id = sqlc.arg(source_id)
      AND (CASE WHEN c.provider = 'web' AND sqlc.arg(section)::text IN ('dns', 'rdap')
                THEN m.dns_key ELSE m.canonical_source_key END) = sqlc.arg(source_key)::text
  )
  AND (
    EXISTS (SELECT FROM harvest_v2.current_results r
      WHERE r.provider = c.provider AND r.content_hash = c.content_hash
        AND r.section = sqlc.arg(section) AND r.condition_key = sqlc.arg(condition_key)
        AND (r.source_key = sqlc.arg(source_key) OR (r.provider = 'web' AND r.section = 'rdap' AND EXISTS (
          SELECT FROM harvest_v2.source_members m WHERE m.product_source_id = sqlc.arg(source_id)
            AND m.dns_key = sqlc.arg(source_key) AND m.rdap_key = r.source_key))))
    OR EXISTS (SELECT FROM harvest_v2.result_buffer r
      WHERE r.provider = c.provider AND r.content_hash = c.content_hash
        AND r.source_key = sqlc.arg(source_key) AND r.section = sqlc.arg(section) AND r.condition_key = sqlc.arg(condition_key))
  );

-- name: SaveCurrentResult :exec
INSERT INTO harvest_v2.current_results
(provider, source_key, section, condition_key, content_hash, observed_at, received_at, egress_region, position, egress_group, partial)
VALUES ($1, $2, $3, $4, $5, $6, statement_timestamp(), $7, $8, $9, $10)
ON CONFLICT (provider, source_key, section, condition_key) DO UPDATE SET
    content_hash = EXCLUDED.content_hash,
    observed_at = EXCLUDED.observed_at,
    received_at = EXCLUDED.received_at,
    egress_region = EXCLUDED.egress_region,
    position = EXCLUDED.position, egress_group = EXCLUDED.egress_group, partial = EXCLUDED.partial;

-- name: AppendResult :exec
INSERT INTO harvest_v2.result_buffer
(provider, position, source_key, section, condition_key, operation, content_hash, observed_at, received_at, egress_region)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, statement_timestamp(), $9);

-- name: AppendRDAPAliases :exec
WITH hosts AS (
    SELECT DISTINCT m.dns_key AS host FROM harvest_v2.source_members m
    JOIN harvest_v2.product_sources p ON p.id = m.product_source_id
    WHERE p.revoked_at IS NULL AND m.rdap_key = sqlc.arg(domain)::text AND m.dns_key <> m.rdap_key
), advanced AS (
    UPDATE harvest_v2.result_heads SET position = position + (SELECT count(*) FROM hosts)
    WHERE provider = 'web' AND EXISTS (SELECT FROM hosts)
    RETURNING position
)
INSERT INTO harvest_v2.result_buffer
(provider, position, source_key, section, condition_key, operation, content_hash, observed_at, received_at, egress_region)
SELECT 'web', advanced.position + 1 - row_number() OVER (ORDER BY hosts.host DESC),
    hosts.host, 'rdap', r.condition_key, r.operation, r.content_hash, r.observed_at, r.received_at, r.egress_region
FROM hosts CROSS JOIN advanced JOIN harvest_v2.result_buffer r ON r.provider = 'web' AND r.position = sqlc.arg(original_position);

-- name: SnapshotResults :many
WITH visible AS (
    SELECT DISTINCT CASE WHEN (r.provider, r.section) = ('web', 'rdap')
        THEN m.dns_key ELSE r.source_key END AS source_key,
        r.provider, r.section, r.condition_key, r.content_hash,
        r.observed_at, r.received_at, r.egress_region, r.position, r.partial
    FROM harvest_v2.current_results r
    JOIN harvest_v2.source_members m ON m.product_source_id = sqlc.arg(source_id)
      AND (CASE WHEN r.provider = 'web' AND r.section = 'dns' THEN m.dns_key
                WHEN r.provider = 'web' AND r.section = 'rdap' THEN m.rdap_key
                ELSE m.canonical_source_key END) = r.source_key
    WHERE r.provider = sqlc.arg(provider)
      AND (sqlc.arg(additions_since)::bigint = 0 OR m.added_version > sqlc.arg(additions_since))
)
SELECT visible.source_key::text AS source_key, visible.section, visible.condition_key, visible.content_hash,
    visible.observed_at, visible.received_at, visible.egress_region, visible.position, visible.partial, c.data
FROM visible JOIN harvest_v2.result_contents c USING (provider, content_hash)
WHERE (visible.source_key, visible.section, visible.condition_key) >
      (sqlc.arg(after_source)::text, sqlc.arg(after_section)::text, sqlc.arg(after_condition)::text)
ORDER BY visible.source_key, visible.section, visible.condition_key
LIMIT sqlc.arg(page_limit);

-- name: IncrementalResults :many
SELECT r.source_key, r.section, r.condition_key, r.content_hash,
    r.observed_at, r.received_at, r.egress_region, r.position, r.operation,
    CASE WHEN r.operation = 'confirmed' THEN NULL ELSE c.data END::jsonb AS data
FROM harvest_v2.result_buffer r
JOIN harvest_v2.result_contents c USING (provider, content_hash)
WHERE r.provider = sqlc.arg(provider)
  AND EXISTS (
    SELECT FROM harvest_v2.source_members m
    WHERE m.product_source_id = sqlc.arg(source_id)
      AND (CASE WHEN r.provider = 'web' AND r.section IN ('dns', 'rdap')
                THEN m.dns_key ELSE m.canonical_source_key END) = r.source_key
  )
  AND r.position > sqlc.arg(after_position)
ORDER BY r.position
LIMIT sqlc.arg(page_limit);

-- name: PruneResultPrefix :many
WITH candidate AS (
    SELECT r.position,
        bool_and(r.received_at < sqlc.arg(cutoff)::timestamptz) OVER (ORDER BY r.position) AS expired_prefix
    FROM harvest_v2.result_buffer r
    WHERE r.provider = sqlc.arg(provider)
    ORDER BY r.position LIMIT 256
)
DELETE FROM harvest_v2.result_buffer AS r USING candidate c
WHERE r.provider = sqlc.arg(provider) AND r.position = c.position AND c.expired_prefix
RETURNING r.position, r.content_hash;

-- name: SaveResultRetentionFloor :exec
UPDATE harvest_v2.result_heads SET retained_through = sqlc.arg(through_position)
WHERE provider = sqlc.arg(provider);

-- name: DeleteUnreferencedResultContent :exec
DELETE FROM harvest_v2.result_contents c
WHERE c.provider = sqlc.arg(provider) AND c.content_hash = ANY(sqlc.arg(hashes)::text[])
  AND NOT EXISTS (
    SELECT 1 FROM harvest_v2.current_results r
    WHERE r.provider = c.provider AND r.content_hash = c.content_hash
  )
  AND NOT EXISTS (
    SELECT 1 FROM harvest_v2.result_buffer b
    WHERE b.provider = c.provider AND b.content_hash = c.content_hash
  );

-- name: ResolveResultSource :one
SELECT id FROM harvest_v2.product_sources
WHERE product_key = $1 AND provider = $2 AND revoked_at IS NULL;

-- name: GetResultRetention :one
SELECT revision, buffer_days, run_days, work_days, orphan_days FROM harvest_v2.result_retention WHERE singleton;

-- name: SaveResultRetention :one
UPDATE harvest_v2.result_retention SET revision = revision + 1, buffer_days = sqlc.arg(buffer_days), run_days = sqlc.arg(run_days), work_days = sqlc.arg(work_days), orphan_days = sqlc.arg(orphan_days)
WHERE singleton AND revision = sqlc.arg(revision)
RETURNING revision, buffer_days, run_days, work_days, orphan_days;
