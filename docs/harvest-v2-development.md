# Native development

Install the Go version in `go.mod`, Task and PostgreSQL 18.
Use the example files to prepare private Center and Worker YAML. The existing
authorized development database is `harvest_dev`.

```powershell
task build
task migrate ACTION=status MIGRATE_WITH=./.local/migrate.yaml
task migrate ACTION=up MIGRATE_WITH=./.local/migrate.yaml
task dev CONFIG=./config.yaml
task dev:worker WORKER_CONFIG=./config.worker.yaml
```

Use separate terminals. The second Worker needs its registered name, token,
health port and actual egress configuration. Ready listeners return 204.
Startup checks schema. DDL runs via the explicit migration command. Use a
database-only private YAML based on `config.migrate.example.yaml`. Use the
dedicated migration role where provisioned. The runtime role gets its required schema access and data access.

`db/migrations/00001_harvest.sql` creates the final schema on an empty database,
tracked in `public.harvest_goose`. When switching a pre-cleanup database, verify
a restorable backup and explicitly carry over durable data and cursor state.

```powershell
task check
task sql:generate
task sql:check
task check:native TEST_CONFIG=<absolute-test-yaml>
task check:native:budget TEST_CONFIG=<absolute-budget-test-yaml>
task check:native:workers TEST_CONFIG=<absolute-worker-test-yaml>
```

Use fresh, disposable loopback `*_native_test` databases. Report fixture results
separately from runtime or upstream checks.
