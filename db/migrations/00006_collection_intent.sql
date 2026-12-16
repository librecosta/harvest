-- +goose Up
ALTER TABLE harvest_v2.collection_requests DROP CONSTRAINT collection_requests_execution_check,
    ADD CONSTRAINT collection_requests_execution_check CHECK (execution IN ('manual', 'prefill', 'initial'));
ALTER TABLE harvest_v2.collection_runs DROP CONSTRAINT collection_runs_execution,
    ADD CONSTRAINT collection_runs_execution CHECK (
        execution = 'manual' OR (execution = 'scheduled' AND plan_id IS NOT NULL)
        OR (plan_id IS NULL AND (execution IN ('prefill', 'initial')
            OR (execution = 'backfill' AND kind = 'steam.events'))));

-- Only an explicit historical window proves the intent of an older run.
UPDATE harvest_v2.collection_runs r SET execution = 'backfill'
WHERE r.execution = 'manual' AND r.kind = 'steam.events' AND r.plan_id IS NULL
    AND r.state = 'running' AND EXISTS (
        SELECT FROM harvest_v2.run_items i WHERE i.run_id = r.id AND i.scope @> '{"window":{"history":true}}');

-- Advance only on committed reservations. This is independent of policy revision.
ALTER TABLE harvest_v2.network_policies ADD COLUMN dispatch_turn bigint NOT NULL DEFAULT 0;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Restore a verified backup to reverse collection intent changes'; END $$;
-- +goose StatementEnd
