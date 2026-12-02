# Operations

## Native processes

Build with `task build`. Run Center with `harvest serve --config <path>`
and Worker with `harvest worker --config <path>`. Each process loads private
YAML. Center connects to its own PostgreSQL 18 database. Worker uses
authenticated HTTP, a stable name and explicitly configured direct or proxy
egress. Keep the Worker name stable between restarts.

Center serves management, Worker and product result routes using independent
credentials. Use loopback for local development and encrypted private
transport or trusted TLS ingress across hosts. Keep the application listeners
and PostgreSQL on their authorized networks. Mount each runtime's YAML
read-only when using the container image.

Each listener serves `/livez` for process liveness and `/readyz` for
its dependencies. Center checks the database schema. Worker readiness needs
an authenticated heartbeat. The container can run the same readiness check
with `harvest healthcheck --config <path>`, adding `--worker` for a Worker.

## Container packaging

Run `task build:linux` on the host, then package the image. Match `ARCH` to
the target platform.

~~~sh
task build:linux
docker build -t harvest:local .
~~~

In the private Center YAML set `http.listen` to `0.0.0.0:8080` for the
provided Compose mapping. The Compose file publishes the Center port only on
host loopback. Set the Worker YAML `center.url` to `http://harvest:8080`
to use the same Compose bridge. Worker readiness stays inside its container.
Set `state_file` to `/var/lib/harvest/cooldowns.json` in the Worker YAML.
Prepare the matching host directory at `./.harvest/worker-state` or select
one through `HARVEST_WORKER_STATE`. Grant container UID 65532 write access.
This local persistence keeps active upstream cooldowns across restarts.
The optional `compose.cn.yaml` overlay attaches the Center to the existing
`librecosta-backend` network for its PostgreSQL connection.

~~~sh
docker compose --profile worker up -d
~~~

Provide the Center YAML through `HARVEST_CONFIG` and Worker YAML through
`HARVEST_WORKER_CONFIG` when their locations differ from the root
`config.yaml` and `config.worker.yaml`. The image accepts the same `migrate`
and runtime commands as the native binary. Mount a private database-only YAML based on `config.migrate.example.yaml`
for the explicit migration command before starting Center.

## Plans and results

Product source state, collection plans and run progress are available through
the private management API. Investigate Provider inventory failures by
checking the recorded outcome and last success time. Center uses the last
complete list while the registration remains active. Keep application
credentials and proxy secrets in their private configuration.
Use the Admin gateway for routine management and its audit trail. Coverage
distinguishes membership across registrations from distinct sources. Run
diagnostics include grouped acquisition outcomes and lease budget settlement.

Use `GET /internal/v2/management/network` to inspect Workers, node
assignments, policies and shared accounts. Assign the same egress group to
paths sharing an actual upstream limit. Configure the Worker and network
policy before preparing plans. Window and daily quotas describe the measured
or documented allowance for that upstream account.
Use the separate `/internal/v2/management/network/status` endpoint for live
node health and quota use.
When the cached IANA RDAP bootstrap map lacks a suffix, the Worker reports
`rdap_registry_missing` and releases the reserved allowance without sending a
registry lookup. Admission waits remain deferred until the budget is available.

For a database outage, restore database access and wait for Center readiness.
Worker claims use fenced leases and durable submission receipts. For a
consumer outage, resume from its last persisted cursor. When Center returns
410, obtain a fresh snapshot and apply the new cursor in the same transaction
as the local result changes. Product consumers record `history_expired` when a
saved position falls below the retained boundary. Bodyless confirmations use
the matching local content or the scoped product content lookup.

For a migration or restore, verify the target and a restorable backup,
stop Harvest writers, and apply the migration explicitly. If restoring a
database from before served result positions, rebuild product cursors from
fresh snapshots. See the [development instructions](harvest-v2-development.md)
for native schema maintenance and [database contract](../contracts/database.md)
for persistence semantics.
