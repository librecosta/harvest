# Harvest

Distributed Steam and Web acquisition in Go. Center owns PostgreSQL state.
Workers claim and execute work over private HTTP.

- Follow [LibreCosta Engineering Standards](https://github.com/librecosta/standards), [rules](.agents/forbidden.md) and [guidance](.agents/recommended.md).
- Start with [documentation](docs/README.md), [architecture](.agents/architecture.md), [development](docs/harvest-v2-development.md) and the [database contract](contracts/database.md).
- For independent Center and Worker packaging, follow [production operations](docs/operations.md).
- `cmd/harvest` is the CLI, `internal` is runtime code, `db/` owns SQL, and `conf/` holds YAML configuration.
- Use `task dev`, `task dev:worker` and `task migrate ACTION=up` for local development. `task check:fast` runs ordinary native checks.

Use the existing local configuration, credentials, databases and services.
Apply development database changes and verify actual service behavior as needed.
Choose verification appropriate to the change. Reuse valid checks for unchanged
behavior and add tests with a concrete regression to detect. Routine documentation
changes do not need cross-service or platform regression runs. Report pending
CI after pushing ordinary changes to `origin/develop`. Finish appropriate
release, migration, security and key integration verification before acceptance.
