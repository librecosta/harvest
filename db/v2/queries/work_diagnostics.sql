-- name: ListRunWorkDiagnostics :many
SELECT i.id, COALESCE(i.shared_work_id, i.id) AS executed_id, i.canonical_source_key, i.scope,
    COALESCE(w.state,i.state)::text AS state,
    COALESCE(w.reason,i.reason,'')::text AS reason, COALESCE(w.attempts,i.attempts) AS attempts,
    COALESCE(w.attempt_limit,i.attempt_limit) AS attempt_limit, COALESCE(w.started_at,i.started_at) AS started_at,
    COALESCE(w.finished_at,i.finished_at) AS finished_at
FROM harvest_v2.run_items i LEFT JOIN harvest_v2.run_items w ON w.id=i.shared_work_id
WHERE i.run_id=sqlc.arg(run_id) AND i.id>sqlc.arg(after_id)
  AND (sqlc.arg(source_search)::text='' OR strpos(lower(i.canonical_source_key),lower(sqlc.arg(source_search)::text))>0)
  AND (NOT sqlc.arg(issues_only)::boolean OR COALESCE(w.state,i.state) IN ('partial','failed','expired')
      OR COALESCE(w.reason,i.reason) IN ('waiting_budget_or_node','request_budget_window_closed','no_eligible_egress'))
ORDER BY i.id LIMIT sqlc.arg(page_limit);

-- name: ListRunWorkGrantDiagnostics :many
SELECT g.id, g.work_id, g.worker_id, g.node_id, g.egress_group, g.region, g.egress_set, g.reserved_at, g.request_until,
    g.expires_at, g.settled_at, g.used, g.failure_stage, g.result_code, g.reassigned, g.diagnostics, g.latency_millis,
    COALESCE(g.advertisement->>'id','')::text AS path_id
FROM (SELECT DISTINCT unnest(sqlc.arg(work_ids)::uuid[]) AS id) work
CROSS JOIN LATERAL (
    SELECT n.* FROM harvest_v2.network_grants n WHERE n.work_id=work.id
    ORDER BY n.generation DESC,n.id DESC LIMIT 16
) g
ORDER BY g.work_id,g.generation,g.id;
