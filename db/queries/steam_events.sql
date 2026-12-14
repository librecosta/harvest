-- name: EnsureSteamProgress :exec
INSERT INTO harvest_v2.steam_event_progress(app_id, language)
VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: LockSteamProgress :one
SELECT * FROM harvest_v2.steam_event_progress
WHERE app_id=$1 AND language=$2 FOR UPDATE;

-- name: SaveSteamProgress :exec
UPDATE harvest_v2.steam_event_progress
SET complete=$3, head=$4, checkpoint=$5, work_id=$6, updated_at=clock_timestamp()
WHERE app_id=$1 AND language=$2;

-- name: SteamProgressStatus :many
SELECT p.language, p.complete, p.checkpoint <> '{}'::jsonb AS unfinished,
       coalesce(i.state IN ('pending','leased') AND r.window_end>clock_timestamp(),false)::boolean AS active
FROM harvest_v2.steam_event_progress p
LEFT JOIN harvest_v2.run_items i ON i.id=p.work_id
LEFT JOIN harvest_v2.collection_runs r ON r.id=i.run_id
WHERE p.app_id=$1 ORDER BY p.language;

-- name: AddSteamEventPage :exec
WITH extended AS (
    UPDATE harvest_v2.collection_runs r SET work_count=work_count+1
    FROM harvest_v2.run_items i WHERE i.id=sqlc.arg(previous)::uuid AND i.run_id=r.id
    RETURNING r.id, i.canonical_source_key
)
INSERT INTO harvest_v2.run_items(id, run_id, canonical_source_key, scope_key, scope)
SELECT sqlc.arg(id)::uuid, id, canonical_source_key, sqlc.arg(scope_key)::text, sqlc.arg(scope)::jsonb FROM extended;
