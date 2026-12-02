# Harvest

Harvest is a standalone Go acquisition service. The Center owns inventories,
plans, leases, budget allocations and product results. Workers acquire sources
through scoped egress and report to the Center over HTTP.

Work only on `develop`. Start with the
[architecture map](.agents/architecture.md), [development instructions](docs/harvest-v2-development.md)
and [database contract](contracts/database.md). The [V2 architecture](docs/harvest-v2-architecture.md)
records the business and protocol decisions.

- Keep GoFurry, Admin and other product dependencies and databases outside
  Harvest. Products integrate through registered inventory and result APIs.
- Coordinate explicitly requested product integration changes across the workspace
  on each repository's `develop` branch. Verify Harvest, each affected regional
  product database and the Admin gateway through their own service boundaries.
- Read one explicit private YAML per process. Preserve independent operator,
  product and Worker credentials and bind each source credential to its
  approved origin. Keep secrets out of logs, CLI arguments and commits.
- Declare Fiber routes in the Center. Keep Worker claims fenced by lease and
  generation, record accepted results and receipts atomically, and route
  Provider calls through the scoped Worker client.
- Use PostgreSQL 18, Goose migrations, sqlc queries and standard-library UUIDv7
  for new entity identities. Startup checks the schema. Apply schema changes
  explicitly after verifying the configured database and migration scope.
- Use native Windows Go and Task for development and run `task check` before
  committing. Use disposable test databases for destructive fixtures. The
  authorized Harvest development database is the existing `harvest_dev`.
- Report isolated tests, actual development schema status and real native
  Center/Worker checks separately. Identify pending acceptance for the changed
  behavior.

After each user-requested implementation task, Codex runs the required tests,
applies necessary migrations to the real development database, verifies the
running service, commits the changes and pushes `origin/develop`. Use the
existing local configuration and authorized development environment. A
concrete access failure calls for a specific blocker report. Codex handles
routine delivery operations directly.

On-demand and prefill requests share the existing Run, Work, network policies, and result store. Use the product- and region-scoped endpoints documented in [Harvest V2 on-demand](docs/harvest-v2-on-demand.md).
