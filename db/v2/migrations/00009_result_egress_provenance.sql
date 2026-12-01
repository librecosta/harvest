-- +goose Up
ALTER TABLE harvest_v2.current_results ADD COLUMN egress_group text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE harvest_v2.current_results DROP COLUMN egress_group;
