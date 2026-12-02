# Harvest

Distributed Steam and Web acquisition in Go. Center owns PostgreSQL state.
Workers claim and execute work over private HTTP.

- Follow [LibreCosta Engineering Standards](https://github.com/librecosta/standards/blob/main/README.md), [rules](.agents/forbidden.md) and [guidance](.agents/recommended.md).
- Start with [architecture](.agents/architecture.md), [development](docs/harvest-v2-development.md) and the [database contract](contracts/database.md).
- `cmd/harvest` is the CLI, `internal` is runtime code, and `db/migrations` and `db/queries` own SQL.
- Use `task build`, `task dev`, `task dev:worker`, `task check` and `task sql:check`.

After implementation, run relevant tests, apply authorized development database
changes, verify the running service, and commit and push `origin/develop`.
Reuse private configuration and report concrete access blockers.
