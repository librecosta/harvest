# Harvest

Harvest acquires shared public-source data for LibreCosta products. The Center
synchronizes product inventories, schedules whole-provider collection and
serves product-scoped results. Independent Workers use authorized egress
to collect Steam and Web data. PostgreSQL 18 stores the Center's inventory,
policies, acquisition state and result buffer.

- Steam covers AppDetails v3, StoreBrowse assets, Store Events, current players,
  news and opt-in Catalog discovery.
- Web covers HTTP and metadata, DNS, verified TLS and bounded discovery.
- Product backends consume authenticated snapshots and incremental results.
  The LibreCosta Admin gateway operates the same Center management API with
  server-held credentials.

## Native development

Install Go 1.27.3 or newer and Task 3. Use the ignored `config.yaml` and
`config.worker.yaml`, following [the development instructions](docs/harvest-v2-development.md)
and the [Center](config.example.yaml) and [Worker](config.worker.example.yaml)
configuration examples. PostgreSQL migrations are explicit.

~~~powershell
task check
task build
./bin/harvest.exe migrate status --config ./config.yaml
./bin/harvest.exe migrate up --config ./config.yaml
./bin/harvest.exe serve --config ./config.yaml
./bin/harvest.exe worker --config ./config.worker.yaml
~~~

Run Center and Worker in separate terminals. Their listener probes are
`/livez` and `/readyz`. The Worker becomes ready after an authenticated
Center heartbeat. The existing `harvest_dev` database is the approved local
schema rebuild target. Follow the development instructions for the one-time
rebuild and use disposable PostgreSQL for tests.

## Packaging

`task build:linux` builds a static host artifact under `bin/linux/amd64`.
To package ARM64, build with `ARCH=arm64` and select `linux/arm64` for the
image. The [operations guide](docs/operations.md) covers private deployment
and read-only YAML mounts.

## Documentation

- [V2 architecture](docs/harvest-v2-architecture.md)
- [V2-B acceptance results](docs/harvest-v2b-acceptance.md)
- [Development and project verification](docs/harvest-v2-development.md)
- [Database contract](contracts/database.md)
- [Steam AppDetails fields](docs/steam-r2-a-details-v3.md), [StoreBrowse assets](docs/steam-r1-b-storebrowse-assets.md), and [Store Events](docs/steam-r3-a-store-events.md)

See [source-aware routing and the R1 acceptance](docs/harvest-v2d-r1-acceptance.md) for routing policy, transport deadlines, and migrations 12–13.

See [on-demand collection and prefill](docs/harvest-v2-on-demand.md) for the V2-D product API, scheduling, and migration 11.
