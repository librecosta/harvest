-- +goose Up
ALTER TABLE harvest_v2.network_grants
    ADD COLUMN request_until timestamptz,
    ADD COLUMN diagnostics jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(diagnostics) = 'object'),
    ADD CONSTRAINT network_grant_request_deadline CHECK (request_until IS NULL OR request_until BETWEEN reserved_at AND expires_at);
CREATE INDEX network_grant_group_window ON harvest_v2.network_grants (egress_group, class, reserved_at);
CREATE INDEX network_grant_account_window ON harvest_v2.network_grants (account_id, reserved_at) WHERE account_id IS NOT NULL;

-- +goose Down
DROP INDEX harvest_v2.network_grant_account_window;
DROP INDEX harvest_v2.network_grant_group_window;
ALTER TABLE harvest_v2.network_grants DROP COLUMN request_until, DROP COLUMN diagnostics;
