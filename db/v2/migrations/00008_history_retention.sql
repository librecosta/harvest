-- +goose Up
ALTER TABLE harvest_v2.result_retention
    ADD COLUMN run_days integer NOT NULL DEFAULT 30 CHECK (run_days BETWEEN 2 AND 180),
    ADD COLUMN work_days integer NOT NULL DEFAULT 14 CHECK (work_days BETWEEN 2 AND 90),
    ADD COLUMN orphan_days integer NOT NULL DEFAULT 30 CHECK (orphan_days BETWEEN 2 AND 180),
    ADD CONSTRAINT result_retention_run_covers_work CHECK (run_days >= work_days);

CREATE INDEX result_orphan_scan ON harvest_v2.current_results(provider, received_at, position);
CREATE INDEX collection_run_retention ON harvest_v2.collection_runs(finished_at, id) WHERE state = 'finished';

-- +goose Down
DROP INDEX harvest_v2.collection_run_retention;
DROP INDEX harvest_v2.result_orphan_scan;
ALTER TABLE harvest_v2.result_retention
    DROP CONSTRAINT result_retention_run_covers_work,
    DROP COLUMN orphan_days, DROP COLUMN work_days, DROP COLUMN run_days;
