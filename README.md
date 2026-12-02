# Harvest

Harvest acquires Steam details, official media, Store Events and hourly
Players, plus website HTTP, DNS, TLS and RDAP. Scheduled collection, manual
refresh and product prefill share Work and the result pipeline.

```powershell
task build
./bin/harvest.exe migrate status --config ./.local/migrate.yaml
./bin/harvest.exe serve --config ./config.yaml
./bin/harvest.exe worker --config ./config.worker.yaml
```

Start from the [Center](config.example.yaml) and [Worker](config.worker.example.yaml)
examples. Prepare the [database](contracts/database.md) before starting Center.
See [native development](docs/harvest-v2-development.md), [operations](docs/operations.md)
and [architecture](.agents/architecture.md).
