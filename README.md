# Harvest

Harvest is a distributed collector for Steam and the public Web. Center schedules work, enforces quotas and commits results in PostgreSQL. Independently deployed Workers fetch evidence over approved network paths. Products consume snapshots and incremental changes.

Steam collection covers storefront details, media, language support, announcements, regional prices and player counts. Web collection covers HTTP metadata, DNS, TLS and RDAP. Scheduled work, manual requests and editorial prefill share execution and result handling.

## Quick start

Use Go 1.27.5, Task and a development PostgreSQL 18 database. Reuse private files in `conf/` or prepare them from the [Center](conf/center.example.yaml), [Worker](conf/worker.example.yaml) and [migration](conf/migrate.example.yaml) examples. Match the Worker identity and token to Center. Check the database target before applying pending migrations.

```sh
task migrate ACTION=status
task migrate ACTION=up
task dev
```

Run `task dev:worker` in another terminal. Confirm the heartbeat and eligible network paths before scheduling work. Run `task check:fast` for routine changes.

See the [documentation index](docs/README.md), [agent guidance](AGENTS.md) and [changelog](CHANGELOG.md).

## License

Harvest uses the [BSD 3-Clause License](LICENSE).
