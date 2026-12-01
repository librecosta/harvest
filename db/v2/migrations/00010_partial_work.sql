-- +goose Up
-- The original checks were unnamed. Both state checks mention completed,
-- whereas the lease and JSON checks do not.
-- +goose StatementBegin
DO $$
DECLARE
    constraint_name text;
    dropped integer := 0;
BEGIN
    FOR constraint_name IN
        SELECT conname FROM pg_catalog.pg_constraint
        WHERE conrelid = 'harvest_v2.run_items'::regclass AND contype = 'c'
          AND pg_catalog.pg_get_constraintdef(oid) LIKE '%''completed''%'
    LOOP
        EXECUTE format('ALTER TABLE harvest_v2.run_items DROP CONSTRAINT %I', constraint_name);
        dropped := dropped + 1;
    END LOOP;
    IF dropped <> 2 THEN
        RAISE EXCEPTION 'expected two Harvest work state constraints';
    END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE harvest_v2.run_items
    ADD CONSTRAINT run_items_state_check CHECK (state IN ('pending', 'leased', 'completed', 'partial', 'failed', 'cancelled', 'expired')),
    ADD CONSTRAINT run_items_finished_state_check
        CHECK ((state IN ('completed', 'partial', 'failed', 'cancelled', 'expired')) = (finished_at IS NOT NULL));
ALTER TABLE harvest_v2.work_receipts
    DROP CONSTRAINT work_receipts_work_state_check,
    ADD CONSTRAINT work_receipts_work_state_check CHECK (work_state IN ('completed', 'partial', 'failed'));
ALTER TABLE harvest_v2.collection_runs ADD COLUMN partial_count bigint NOT NULL DEFAULT 0 CHECK (partial_count >= 0);

WITH moved AS (
    UPDATE harvest_v2.run_items i SET state = 'partial'
    FROM harvest_v2.work_receipts receipt
    WHERE receipt.work_id = i.id AND receipt.lease_generation = i.lease_generation
      AND i.state = 'failed' AND receipt.result_state = 'partial'
    RETURNING i.run_id
), counts AS (
    SELECT run_id, count(*) AS partial FROM moved GROUP BY run_id
)
UPDATE harvest_v2.collection_runs r SET
    partial_count = counts.partial,
    failed_count = r.failed_count - counts.partial,
    result = CASE WHEN r.result = 'failed' THEN 'partial' ELSE r.result END
FROM counts WHERE r.id = counts.run_id AND r.state = 'finished';

UPDATE harvest_v2.work_receipts SET work_state = 'partial'
WHERE work_state = 'failed' AND result_state = 'partial';

-- +goose Down
UPDATE harvest_v2.run_items SET state = 'failed' WHERE state = 'partial';
UPDATE harvest_v2.work_receipts SET work_state = 'failed' WHERE work_state = 'partial';
UPDATE harvest_v2.collection_runs SET
    failed_count = failed_count + partial_count,
    result = CASE WHEN completed_count = 0 AND NOT catalog_continues THEN 'failed' ELSE result END
WHERE state = 'finished' AND partial_count > 0;

ALTER TABLE harvest_v2.run_items
    DROP CONSTRAINT run_items_state_check,
    DROP CONSTRAINT run_items_finished_state_check,
    ADD CONSTRAINT run_items_state_check CHECK (state IN ('pending', 'leased', 'completed', 'failed', 'cancelled', 'expired')),
    ADD CONSTRAINT run_items_finished_state_check
        CHECK ((state IN ('completed', 'failed', 'cancelled', 'expired')) = (finished_at IS NOT NULL));
ALTER TABLE harvest_v2.work_receipts
    DROP CONSTRAINT work_receipts_work_state_check,
    ADD CONSTRAINT work_receipts_work_state_check CHECK (work_state IN ('completed', 'failed'));
ALTER TABLE harvest_v2.collection_runs DROP COLUMN partial_count;
