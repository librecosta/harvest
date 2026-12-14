# Harvest operations

Use the same verified `ghcr.io/librecosta/harvest:sha-<full-sha>` image for Center, migration and every Worker. Keep a clean master checkout and record the previous revision, image digest and private configuration. The [workflow](../.github/workflows/check.yml) tests development changes and the pre-master push separately. Merge the successful candidate into master by PR with ancestry and tree intact. The publisher verifies the candidate, migrates a test database, checks the runtime and verifies the Linux amd64 registry image.

## Configuration

| Role | Deployment contract |
| --- | --- |
| Center | [Compose](../deploy/compose.yaml) project and service `harvest`. `HARVEST_CONFIG` selects the [Center YAML](../deploy/center.example.yaml). Keep PostgreSQL on `librecosta-backend`. Admin uses private service discovery. |
| Worker | [Compose](../deploy/worker.compose.yaml) project `harvest-worker` and service `worker`. Set `HARVEST_WORKER_CONFIG` and `HARVEST_WORKER_STATE` for each host. See [Worker YAML](../deploy/worker.example.yaml). |
| Maintenance | Use the target image with a separate read-only [migration YAML](../deploy/migrate.example.yaml). Only the Center database host runs migration. |

Set `HARVEST_IMAGE` to the selected image. Keep host overrides and external environment files. Validate the effective Compose projects before changing services. Center listens behind a private HTTPS gateway. Keep operator access private. Preserve the [route boundaries](../deploy/nginx.example.conf) when using another gateway. Verify TLS and match each product inventory origin exactly.

Issue different credentials for operators, Workers, product requests and inventory reads. Each Worker needs a stable authorized name and its own persistent state directory writable by UID 65532 (mode 0700). Preserve its cooldown file. Configure actual egress profiles and group paths sharing upstream limits. Check authenticated heartbeats, routes, budgets and source registration before starting plans.

## Database

Provision a new PostgreSQL 18 database once with [provision.sql](../deploy/database/provision.sql) as administrator. Set separate passwords securely. Existing installations retain their data and roles. Use `harvest_migrator` for `harvest`. Run `migrate status --config /run/migrate.yaml` with the target image and maintenance mount. For pending changes, run `migrate up` during coordinated maintenance. SQL and Go migrations are embedded.

Apply that revision's [grants.sql](../deploy/database/grants.sql) as the migrator after migration or grant changes. Verify status again. Center uses `harvest_runtime` with access to `harvest_v2` and read access to `public.harvest_goose`. Workers have no database credentials.

## Coordinated updates

1. Verify the same release, images, private configuration and a recoverable backup on both hosts while writers are healthy. Include Center PostgreSQL, configuration, gateway certificates and Worker state.
2. Pause remote Workers first. Confirm the pause, stop the local Worker and then Center. Apply database maintenance once. Never resume a Worker against an incompatible Center.
3. Start Center first. Verify readiness and authenticated access, then start the local and remote Workers. Check both heartbeats, a normal work receipt and provider progress.
4. Verify [collection plans and history](harvest-v2-on-demand.md). A new supported kind does not create an operator schedule. Inspect existing plans before adding missing coverage.

If a step fails, hold the remaining Workers. Preserve database and Worker evidence. Roll back images only when schema and state remain compatible. Database recovery is separate. Preserve source UUIDs, membership versions and delivered positions. A restored Center behind a product cursor requires snapshot recovery and a recorded gap.
