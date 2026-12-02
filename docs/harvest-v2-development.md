# Harvest V2 development

Use Windows Go 1.27.3 or newer, Task 3 and PostgreSQL 18. Copy the Center
and Worker examples to the ignored `config.yaml` and `config.worker.yaml`.
Fill in the settings and service credentials for the development environment
in those files. Center and Worker load their respective explicit YAML.

## Rebuild the approved development schema

The one-time rebuild uses the existing `harvest_dev` database from the
private Center configuration. Identify the database and its owner before
maintenance. Stop the Center, Workers and old Consumers. Keep a local copy
of the original configuration and verify the archive listing if taking a
backup.

Remove the old Harvest-owned schema and its legacy Goose metadata only
within the approved development target. Check the resulting target before
applying V2 migrations. Keep the development database and connection
settings as provisioned. The migrations create `harvest_v2` and its Goose
ledger. Fresh disposable databases can run the same V2 migrations directly.

~~~powershell
task build
./bin/harvest.exe migrate status --config ./config.yaml
./bin/harvest.exe migrate up --config ./config.yaml
./bin/harvest.exe migrate status --config ./config.yaml
~~~

## Run Center and Worker

~~~powershell
./bin/harvest.exe serve --config ./config.yaml
./bin/harvest.exe worker --config ./config.worker.yaml
~~~

Run these commands in separate terminals. The examples use loopback ports
18080 for Center and 18083 for Worker. Startup checks the schema. Both
processes expose `/livez` and `/readyz`. A Worker becomes ready on its first
authenticated heartbeat. Stop foreground development processes with Ctrl+C.

## Exercise the service boundaries

- An operator Bearer credential grants access to
  `/internal/v2/management`. Product sources, plans and retention revisions
  prevent overwriting concurrent changes.
- Check `GET /internal/v2/management/network` before starting a Run. Use the
  `PUT` operations under `/network/workers`, `/network/nodes` and
  `/network/policies` to enable the Worker name, its local egress path and
  the applicable request classes. Use `/network/accounts` for documented
  shared upstream limits. Use revision zero to create entries and the current
  revision for edits.
- Register each product and Provider with `POST /internal/v2/management/product-sources`.
  The credential reference must have an approved origin in the Center YAML.
  `POST /internal/v2/management/product-sources/sync/{provider}` fetches the complete
  Steam AppID or Web Origin list. Failed fetches preserve prior membership.
- `POST /internal/v2/management/plans/{id}/run` prepares the full active
  inventory for the plan's request conditions. List its runs at
  `GET /internal/v2/management/plans/{id}/runs`.
- `GET /internal/v2/management/runs` lists retained Runs across plans and
  direct collection in descending creation order. Optional filters are
  `plan` (plan UUID or `on-demand`), `kind`, `execution` (`scheduled`,
  `manual` or `prefill`), `view` (`active` or `attention`) and `from`
  (inclusive RFC 3339 creation time). Active includes preparing and running;
  attention includes partial and failed runs. The response contains `items`
  and an optional `next_page` cursor. Pass it unchanged as `after` with
  the same filters. `limit` defaults to 20 and may be 1–50.
- Check `GET /internal/v2/management/product-sources/coverage` for member and
  distinct source counts, `GET /internal/v2/management/runs/{id}/diagnostics`
  for bounded Work outcomes and reserved budget settlement, and
  `GET /internal/v2/management/network/status` for live node and budget state.
  Admin calls these routes from its authenticated server-side gateway.
- Scope each product credential to `<product_key>/<region>`. Read
  `GET /internal/v2/results/{provider}/snapshot` and use `next_page` to
  finish pagination. Persist the returned `cursor` with local application of
  results. The maximum page size is 50. Poll
  `GET /internal/v2/results/{provider}?after=<cursor>`.
  A 410 response calls for a fresh snapshot. Persist `history_expired` as a
  history gap when a saved position was pruned. Membership or registration
  changes require a new snapshot and identify their own reason.
- A `confirmed` increment may omit its body. Match the local body by source,
  section, condition and hash. If it is missing, query
  `GET /internal/v2/results/{provider}/content` with `source_key`, `section`,
  `condition_key` and `content_hash`. The lookup enforces current product
  membership and can retrieve retained bodies. Keep the confirmation's
  observation time when applying the recovered body.
- Manage result buffer retention through `GET` and `PUT` on
  `/internal/v2/management/result-retention`. Center prunes expired entries
  in bounded batches while retaining current results with active owners.

Steam Events uses separate `event_article` and `event_interactions` result
sections. Each uses the AppID as its source key and a JSON condition key
containing `announcement_gid` and the actual Steam `language` code.
The same condition key joins an article to its most recent known interaction
counts. A counter change advances only the interaction section.

Steam Catalog discovery runs only when an operator invokes or enables a
`steam.catalog` plan. Give the selected Worker its own `steam_catalog_key`
and configure the `steam_web_api` policy and any applicable shared account.
Each Run admits up to 64 pages of up to 64 AppIDs. A later Run resumes from
the last committed continuation if the window or page limit stops the scan.
Read discovered entries through `GET /internal/v2/management/catalog/steam`
with `after` and `limit`. Product credentials can list them through the
read-only `GET /internal/v2/discovery/steam/catalog` using the same pagination.
Product membership changes when the product's inventory reflects an intake.

## Verify the change

~~~powershell
task check
task check:native TEST_CONFIG=<disposable-center-yaml>
task check:native:workers TEST_CONFIG=<fresh-disposable-worker-test-center-yaml>
task check:native:budget TEST_CONFIG=<fresh-disposable-budget-test-center-yaml>
~~~

The native tasks use migrated, disposable loopback PostgreSQL databases
with names ending in `_native_test`. The Worker suite requires an empty
product registry and starts two native Worker subprocesses against an
actual Center. The budget suite requires a fresh database and verifies the
shared ledger across two egress groups and the current Players slot. The
remaining native suites cover registry, snapshots, Steam Events persistence
and partially successful Work. See the
[V2-B acceptance record](harvest-v2b-acceptance.md) for development runtime evidence.
The [V2-D-R2 acceptance record](harvest-v2d-r2-acceptance.md) covers Web HTTP routing,
grant rollover, bounded metadata and source-level diagnostics.
The [operations guide](operations.md) documents deployment and recovery.
