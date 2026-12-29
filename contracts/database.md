# PostgreSQL ownership

Center owns `harvest_v2` and the `public.harvest_goose` migration ledger.
`db/migrations/` contains the SQL migrations. The CLI also registers the
Go migration that backfills Web domain identities with the same public-suffix
rules as inventory sync. SQL input lives in `db/queries`, with output in
`internal/database/queries`.

A current source registration is unique by product key and provider. A product credential selects that product. Each provider retains an independent source UUID and result cursor.
Migration 00004 retains the former identity fields in product_source_region_history and stops on active identity conflicts.

Migration 00005 permits the HK price plan and stores a Steam traversal
checkpoint per AppID and requested language. Completed walks keep the head
and coverage flag. Reapply the deployment grants after migrating.

Migration 00006 allows `initial` product requests and `initial` and `backfill`
Runs. Only active manual event Runs with historical Work are reclassified.
The dispatch turn belongs to the network policy's group and request class.
Grant insertion advances it atomically without changing the policy revision.

Migration 00007 stores the last accepted initial version, request contract
and request UUID on each source member. Admission holds the registration
lock and writes coverage with the Runs. An unchanged sync preserves it.
Removing the member retires it. The UUID deliberately outlives expiring
request details. Reapply the existing deployment grants after migration.

Migration 00008 records each member's addition version and the most recent
removal version for each registration. Existing baselines older than the
migration use a full snapshot. Steam Work records the result position in
the same transaction as its receipt, including successful empty responses.

Sources, membership versions, plans, workers, nodes and policies are
durable. Fenced lease acceptance, result writes and settlement are
transactional. `group_usage` and `account_usage` provide the common
window attribution and active concurrency ledger.

Web members retain their normalized origin, DNS hostname and RDAP
registrable domain. Domain keys are absent for IP origins. RDAP current
content is stored once per domain and projected to subscribed hostnames at
read time. Incremental RDAP delivery assigns each hostname its own position
within the same transaction, and references the shared content hash.
A domain or membership change requires a fresh snapshot.

Current results track whether an observation is partial. Snapshots expose
`partial: true` when applicable. Incremental partial evidence uses the
existing `partial` operation. An initial partial row can be replaced by a
complete observation, and complete current rows are protected from partial
updates.

Heads and retained floors are monotonic per provider. Short-lived
incremental results, Work history and orphan content age out. Product
databases own long-term observations and editorial content.

Preserve result positions and member versions when replacing a database.
If a restored database precedes served positions,
product consumers need a fresh snapshot and a recorded history gap.
