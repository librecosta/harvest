# Harvest

Distributed Steam and Web acquisition in Go. Center owns PostgreSQL state.
Workers claim and execute work over private HTTP.

- Follow [LibreCosta Engineering Standards](https://github.com/librecosta/standards), [rules](.agents/forbidden.md) and [guidance](.agents/recommended.md).
- Start with [architecture](.agents/architecture.md), [development](docs/harvest-v2-development.md) and the [database contract](contracts/database.md).
- For independent Center and Worker packaging, follow [production operations](docs/operations.md).
- `cmd/harvest` is the CLI, `internal` is runtime code, `db/` owns SQL, and `conf/` holds YAML configuration.
- Use `task dev`, `task dev:worker` and `task migrate ACTION=up` for local development. `task check` runs the full checks.

Use the existing local configuration, credentials, databases and services.
Apply development database changes and verify actual service behavior as needed.
Choose verification appropriate to the change, then commit and push `origin/develop`.
Report concrete blockers when they occur.
