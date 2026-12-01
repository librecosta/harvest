# Architecture

Harvest runs one Go binary as a Center or Worker. Each process reads its
explicit YAML. PostgreSQL 18 holds Center state. Workers carry local egress
and Provider credentials and use authenticated, private HTTP to reach Center.

| Path | Responsibility |
| --- | --- |
| `cmd/harvest`, `internal/command`, `internal/config` | Normal process commands, lifecycle and typed startup configuration |
| `internal/center` | Fiber routes, role-separated authentication, scheduling and retention loops |
| `internal/registry` | Registered product inventories, Provider canonicalization and atomic member replacement |
| `internal/collection` | Plans, Run windows, deduplicated Work, lease fencing and receipts |
| `internal/network` | Nodes, egress-group ownership, request classes, quota allocation and capacity estimates |
| `internal/worker`, `internal/collectors` | Polling, bounded execution, request validation and Provider adaptation |
| `internal/provider`, `internal/egress` | Steam/Web parsing, validated upstream routing and response bounds |
| `internal/results` | Current evidence, samples, snapshots, incremental cursors and retention |
| `db/v2/migrations`, `db/v2/queries`, `internal/database/v2queries` | Goose schema, sqlc input and generated bindings |

Center synchronizes complete inventories per Provider outside database
transactions. A successful request atomically replaces its source's members
at the expected revision. Failed or invalid snapshots preserve the last
successful membership. Run preparation freezes shared work across active
members and includes explicit request conditions.

Workers apply request-class limits for the effective egress group. The Center
owns any shared account allocations. Claims and receipts use lease and
generation fences. Result writes serialize position assignment on the
Provider head and commit with accepted Work. Product readers use membership
and registration-bound cursors in consistent database snapshots.

The [V2 architecture](../docs/harvest-v2-architecture.md) defines system
semantics. The [database contract](../contracts/database.md) identifies
persistence boundaries. Follow the [development instructions](../docs/harvest-v2-development.md)
for the native entry points.
