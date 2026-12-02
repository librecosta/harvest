# PostgreSQL ownership

Center owns `harvest_v2` and the `public.harvest_goose` migration ledger.
`db/migrations/00001_harvest.sql` initializes the schema. SQL input lives in
`db/queries`, with output in `internal/database/queries`.

Sources, membership versions, plans, workers, nodes and policies are
durable. Fenced lease acceptance, result writes and settlement are
transactional. `group_usage` and `account_usage` provide the common
window attribution and active concurrency ledger.

Heads and retained floors are monotonic per provider. Short-lived
incremental results, Work history and orphan content age out. Product
databases own long-term observations and editorial content.

Verify a backup before schema cutover. Preserve result positions and member
versions when possible. If a restored database precedes served positions,
product consumers need a fresh snapshot and a recorded history gap.
