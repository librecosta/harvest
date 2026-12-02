-- name: PruneFinishedCollectionWork :execrows
WITH candidates AS (
    SELECT i.id FROM harvest_v2.collection_runs r
    JOIN harvest_v2.run_items i ON i.run_id = r.id
    WHERE r.state = 'finished' AND r.finished_at < sqlc.arg(cutoff)::timestamptz
      AND NOT EXISTS (SELECT 1 FROM harvest_v2.network_grants g WHERE g.work_id = i.id)
      AND NOT EXISTS (SELECT FROM harvest_v2.collection_request_runs l JOIN harvest_v2.collection_requests q ON q.id = l.request_id WHERE l.run_id = r.id AND q.expires_at > clock_timestamp())
      AND NOT EXISTS (SELECT FROM harvest_v2.run_items linked WHERE linked.shared_work_id = i.id AND linked.state = 'pending')
    ORDER BY r.finished_at, r.id, i.id LIMIT 256
    FOR UPDATE OF i SKIP LOCKED
)
DELETE FROM harvest_v2.run_items i USING candidates c WHERE i.id = c.id;

-- name: PruneFinishedCollectionSources :execrows
WITH candidates AS (
    SELECT s.run_id, s.canonical_source_key, s.product_source_id
    FROM harvest_v2.collection_runs r JOIN harvest_v2.run_sources s ON s.run_id = r.id
    WHERE r.state = 'finished' AND r.finished_at < sqlc.arg(cutoff)::timestamptz
      AND NOT EXISTS (SELECT 1 FROM harvest_v2.run_items i WHERE i.run_id = r.id)
    ORDER BY r.finished_at, r.id, s.canonical_source_key, s.product_source_id LIMIT 256
    FOR UPDATE OF s SKIP LOCKED
)
DELETE FROM harvest_v2.run_sources s USING candidates c
WHERE (s.run_id, s.canonical_source_key, s.product_source_id) = (c.run_id, c.canonical_source_key, c.product_source_id);

-- name: PruneFinishedCollectionRuns :execrows
WITH candidates AS (
    SELECT r.id FROM harvest_v2.collection_runs r
    WHERE r.state = 'finished' AND r.finished_at < sqlc.arg(cutoff)::timestamptz
      AND NOT EXISTS (SELECT 1 FROM harvest_v2.run_items i WHERE i.run_id = r.id)
      AND NOT EXISTS (SELECT 1 FROM harvest_v2.run_sources s WHERE s.run_id = r.id)
    ORDER BY r.finished_at, r.id LIMIT 32 FOR UPDATE OF r SKIP LOCKED
)
DELETE FROM harvest_v2.collection_runs r USING candidates c WHERE r.id = c.id;

-- name: PruneOrphanedCurrentResults :many
WITH candidates AS (
    SELECT r.provider, r.source_key, r.section, r.condition_key
    FROM harvest_v2.current_results r
    WHERE r.provider = sqlc.arg(provider) AND r.received_at < sqlc.arg(cutoff)::timestamptz
      AND NOT EXISTS (
          SELECT FROM harvest_v2.source_members m
          JOIN harvest_v2.product_sources p ON p.id = m.product_source_id
          WHERE p.provider = r.provider AND p.revoked_at IS NULL
            AND (m.canonical_source_key = r.source_key OR (
                r.provider = 'web' AND r.section IN ('dns', 'rdap') AND
                split_part(split_part(split_part(m.canonical_source_key, '://', 2), '/', 1), ':', 1) = r.source_key
            ))
      )
      AND NOT EXISTS (
          SELECT FROM harvest_v2.run_sources m
          JOIN harvest_v2.collection_runs active ON active.id = m.run_id
          JOIN harvest_v2.product_sources p ON p.id = m.product_source_id
          WHERE active.state <> 'finished' AND active.provider = r.provider AND p.revoked_at IS NULL
            AND m.canonical_source_key = r.source_key
      )
    ORDER BY r.received_at, r.position LIMIT 128
)
DELETE FROM harvest_v2.current_results r USING candidates c
WHERE (r.provider, r.source_key, r.section, r.condition_key) =
      (c.provider, c.source_key, c.section, c.condition_key)
RETURNING r.content_hash;
