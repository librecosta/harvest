# Database ownership

Harvest uses its own database within PostgreSQL 18. Center uses the database
for configuration, scheduling and observations. Products and Workers use
authenticated HTTP. Their data remains in their respective systems.

Goose files in [`db/v2/migrations`](../db/v2/migrations) define the
`harvest_v2` schema. SQL lives in [`db/v2/queries`](../db/v2/queries) and
sqlc generates pgx methods in
[`internal/database/v2queries`](../internal/database/v2queries). Use
`task sql:generate` and `task sql:check` when these definitions change.
Application identifiers use UUIDv7. Database time governs persisted lease
deadlines, scheduling eligibility and transactions.

- Source membership changes independently of results. Complete snapshot
  validation and HTTP finish before the transaction. Source revision and sync
  generation checks fence the replacement. Only a changed membership set
  advances its member version.
- Work leases carry an owner, ID and generation. An accepted submission commits
  scope-validated observations, Work state and a durable replay receipt
  together. Revocation removes future demand when no other registered product
  needs the same source.
- The result buffer uses the per-Provider row lock to assign positions in
  commit order. Read transactions establish a stable access, membership and
  retention view. Resume cursors bind the Provider and product registration.
  A cursor outside retained history calls for a fresh snapshot.
- Current results, committed observations and retained content have distinct
  purposes. Pruning advances the retained-through watermark in the same
  transaction as buffer deletion and frees content after its final reference.

Use explicit `harvest migrate status --config <path>` and
`harvest migrate up --config <path>`. The approved rebuilding of the schema
within the existing `harvest_dev` development database is a one-time
maintenance operation. Verify that target and a restorable backup before the
rebuild. Use a separately named loopback database for destructive fixtures.
See the [development instructions](../docs/harvest-v2-development.md).
