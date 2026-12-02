-- +goose Up
ALTER TABLE harvest_v2.collection_runs
    ALTER COLUMN plan_id DROP NOT NULL,
    ALTER COLUMN plan_revision DROP NOT NULL,
    ADD COLUMN execution text NOT NULL DEFAULT 'scheduled',
    ADD CONSTRAINT collection_runs_execution CHECK (
        (execution = 'scheduled' AND plan_id IS NOT NULL)
        OR execution IN ('manual', 'prefill')
    );
UPDATE harvest_v2.collection_runs SET execution = 'manual' WHERE slot_at IS NULL;
ALTER TABLE harvest_v2.run_items
    ADD COLUMN shared_work_id uuid REFERENCES harvest_v2.run_items(id) ON DELETE SET NULL,
    ADD COLUMN requested_at timestamptz;
CREATE INDEX collection_shared_work ON harvest_v2.run_items (shared_work_id) WHERE shared_work_id IS NOT NULL;
CREATE INDEX collection_work_match ON harvest_v2.run_items (canonical_source_key, scope_key, run_id)
    WHERE state IN ('pending', 'leased', 'completed') AND shared_work_id IS NULL;

CREATE TABLE harvest_v2.collection_requests (
    id uuid PRIMARY KEY,
    product_source_id uuid NOT NULL REFERENCES harvest_v2.product_sources(id),
    execution text NOT NULL CHECK (execution IN ('manual', 'prefill')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX collection_request_expiry ON harvest_v2.collection_requests (expires_at);
CREATE INDEX collection_request_owner ON harvest_v2.collection_requests (product_source_id, created_at);
CREATE TABLE harvest_v2.collection_request_runs (
    request_id uuid NOT NULL REFERENCES harvest_v2.collection_requests(id) ON DELETE CASCADE,
    run_id uuid NOT NULL REFERENCES harvest_v2.collection_runs(id) ON DELETE CASCADE,
    PRIMARY KEY (request_id, run_id),
    UNIQUE (run_id)
);

UPDATE harvest_v2.collection_plans SET enabled = false, revision = revision + 1, updated_at = clock_timestamp()
WHERE kind = 'steam.news' AND enabled;

-- +goose Down
DROP TABLE harvest_v2.collection_request_runs;
DROP TABLE harvest_v2.collection_requests;
DROP INDEX harvest_v2.collection_work_match;
DROP INDEX harvest_v2.collection_shared_work;
ALTER TABLE harvest_v2.run_items DROP COLUMN requested_at, DROP COLUMN shared_work_id;
DELETE FROM harvest_v2.collection_runs r
WHERE r.plan_id IS NULL AND NOT EXISTS (
    SELECT FROM harvest_v2.run_items i JOIN harvest_v2.network_grants g ON g.work_id = i.id WHERE i.run_id = r.id
);
ALTER TABLE harvest_v2.collection_runs
    DROP CONSTRAINT collection_runs_execution,
    DROP COLUMN execution,
    ALTER COLUMN plan_id SET NOT NULL,
    ALTER COLUMN plan_revision SET NOT NULL;
