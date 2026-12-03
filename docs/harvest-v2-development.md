# Native development

Install the Go version in `go.mod` and Task. Use the existing private
`conf/center.yaml`, `conf/worker.yaml` and `conf/migrate.yaml` with the
configured PostgreSQL 18 development database. The tracked `conf/*.example.yaml`
files show each configuration's fields.

```powershell
task migrate ACTION=status
task migrate ACTION=up
task dev
# In another terminal
task dev:worker
```

`task stop` stops this checkout's Center. Stop a foreground Worker with Ctrl+C.
A second Worker needs its own name, token, health port and egress settings.

Run the CLI from the repository root for the same defaults. It also accepts an
explicit `--config <path>`. The Task equivalents are `CONFIG` for Center,
`WORKER_CONFIG` for Worker and `MIGRATE_WITH` for migration.

```powershell
task dev:worker WORKER_CONFIG=conf/worker-02.yaml
task migrate ACTION=status MIGRATE_WITH=conf/migrate.yaml
```

`db/migrations/00001_harvest.sql` initializes PostgreSQL, tracked in
`public.harvest_goose`. Apply schema changes with the migration command.
Center checks the schema on startup. Use a database-only migration YAML with
the migration role where provisioned.

Run the affected Go tests for routine changes. `task sql:generate` refreshes
the bindings, and `task sql:check` validates migrations and generated SQL.
`task check` runs the full repository checks.
The optional `task check:native`, `task check:native:workers` and
`task check:native:budget` tasks write fixture rows to a PostgreSQL database
selected by `TEST_CONFIG`. These test fixtures use loopback databases named
`*_native_test`; daily development uses the configured development database.
