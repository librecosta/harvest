# Harvest

Harvest acquires Steam details, official media, Store Events and hourly
Players, plus website HTTP, DNS, TLS and RDAP. Scheduled collection, manual
refresh and product prefill share Work and the result pipeline.

Use the existing private YAML in `conf/`. For a new checkout, use the
[Center](conf/center.example.yaml), [Worker](conf/worker.example.yaml)
and [migration](conf/migrate.example.yaml) examples.

```powershell
task migrate ACTION=up
task dev
# In another terminal
task dev:worker
```

See [native development](docs/harvest-v2-development.md), [operations](docs/operations.md)
and the [architecture map](.agents/architecture.md).

Harvest uses the [MIT License](LICENSE). Third-party notices included in the
runtime image are in [licenses/](licenses/).
