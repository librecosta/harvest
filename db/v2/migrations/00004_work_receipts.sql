-- +goose Up
CREATE TABLE harvest_v2.work_receipts (
    work_id uuid NOT NULL REFERENCES harvest_v2.run_items(id) ON DELETE CASCADE,
    lease_generation bigint NOT NULL CHECK (lease_generation > 0),
    lease_id uuid NOT NULL,
    lease_owner text NOT NULL,
    digest bytea NOT NULL CHECK (octet_length(digest) = 32),
    work_state text NOT NULL CHECK (work_state IN ('completed', 'failed')),
    result_state text NOT NULL CHECK (result_state IN ('succeeded', 'partial', 'failed')),
    accepted_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (work_id, lease_generation)
);

-- +goose Down
DROP TABLE harvest_v2.work_receipts;
