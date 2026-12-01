-- name: GetSteamCatalogCursor :one
SELECT next_app_id FROM harvest_v2.steam_catalog_progress WHERE singleton;

-- name: AdvanceSteamCatalogCursor :execrows
UPDATE harvest_v2.steam_catalog_progress SET next_app_id = sqlc.arg(next_app_id)
WHERE singleton AND next_app_id = sqlc.arg(expected_app_id);

-- name: InsertSteamCatalogWork :exec
INSERT INTO harvest_v2.run_items (id, run_id, canonical_source_key, scope_key, scope, params)
VALUES ($1, $2, 'public', $3, $4, $5);

-- name: LockSteamCatalogRunForWork :exec
SELECT r.id FROM harvest_v2.collection_runs r
JOIN harvest_v2.run_items i ON i.run_id = r.id
WHERE i.id = $1 AND r.kind = 'steam.catalog'
FOR UPDATE OF r;

-- name: GetSteamCatalogWorkInput :one
SELECT run_id, params FROM harvest_v2.run_items WHERE id = $1;

-- name: AddSteamCatalogPageToRun :execrows
UPDATE harvest_v2.collection_runs SET work_count = work_count + 1
WHERE id = sqlc.arg(id) AND kind = 'steam.catalog' AND state = 'running'
  AND work_count < sqlc.arg(page_limit)::bigint AND window_end > clock_timestamp();

-- name: MarkSteamCatalogContinuation :exec
UPDATE harvest_v2.collection_runs SET catalog_continues = true
WHERE id = $1 AND kind = 'steam.catalog' AND state = 'running';

-- name: UpsertSteamCatalogPage :exec
INSERT INTO harvest_v2.steam_catalog_entries (app_id, name, last_modified, price_change_number, observed_at)
SELECT item.appid, item.name, item.last_modified, item.price_change_number, sqlc.arg(observed_at)::timestamptz
FROM jsonb_to_recordset(sqlc.arg(apps)::jsonb) AS item(appid bigint, name text, last_modified bigint, price_change_number numeric(20, 0))
ON CONFLICT (app_id) DO UPDATE SET name = excluded.name, last_modified = excluded.last_modified,
    price_change_number = excluded.price_change_number, observed_at = excluded.observed_at
WHERE (steam_catalog_entries.last_modified, steam_catalog_entries.observed_at)
    <= (excluded.last_modified, excluded.observed_at);

-- name: ListSteamCatalogEntries :many
SELECT app_id, name, last_modified, price_change_number::text AS price_change_number, observed_at FROM harvest_v2.steam_catalog_entries
WHERE app_id > sqlc.arg(after_app_id)::bigint
ORDER BY app_id LIMIT sqlc.arg(page_limit)::integer;
