# Harvest architecture

Center reads inventories, freezes scope, schedules work and serves authorized
results. Workers heartbeat, claim work, acquire evidence through a scoped
egress session and submit receipts. PostgreSQL owns Center state. Product
databases own editorial data and long-term business projections.

| Path | Responsibility |
| --- | --- |
| `cmd/harvest`, `internal/command`, `internal/config` | CLI, lifecycle and configuration loading |
| `conf/`, `deploy/` | Local YAML and examples, Compose deployment |
| `internal/center/url.go`, `internal/protocol` | Management, product and Worker HTTP |
| `internal/registry` | Inventory synchronization and membership |
| `internal/collection` | Plans, Runs, shared Work, leases and receipts |
| `internal/network` | Egress ownership, grants, route readiness and capacity |
| `internal/worker`, `internal/provider`, `internal/egress` | Worker and typed Steam/Web operations, admission and transport |
| `internal/results` | Current results, bounded buffer, snapshots and cursors |
| `db/migrations`, `db/queries`, `internal/database/queries` | Goose, SQL inputs and generated bindings |

## Acquisition boundary

Providers send upstream requests through their scoped Worker session. The
session admits each request under the active grant and local limits, keeps
the request within its deadline and assigned egress, and records actual
usage. Web connections validate public addresses before each dial and after
redirects, pin approved addresses against DNS rebinding, and verify TLS.
Keep these boundaries when extending a provider.

See [execution and results](../docs/harvest-v2-architecture.md),
[product requests](../docs/harvest-v2-on-demand.md) and
[operations](../docs/operations.md).
