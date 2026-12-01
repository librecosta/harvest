# Harvest V2 development

The V2 implementation starts with a separate Center and PostgreSQL database. See [the architecture contract](harvest-v2-architecture.md) for the intended cutover and [AGENTS.md](../AGENTS.md) for repository verification.

## Start the Center

Provision an empty, dedicated PostgreSQL 18 database. Copy `config.v2.example.yaml` to the ignored `config.v2.yaml` and enter the new database credentials and a generated operator credential. Leave the V1 database and runtime configuration in place.

```powershell
task build
./bin/harvest.exe v2 migrate status --config ./config.v2.yaml
./bin/harvest.exe v2 migrate up --config ./config.v2.yaml
./bin/harvest.exe v2 serve --config ./config.v2.yaml
```

Startup checks the Schema and does not run migrations. `GET /readyz` returns 204 when the Center can use the database. The Center accepts authenticated requests on the configured private listener. Use the private network or TLS ingress for cross-host access.

## Exercise the current endpoints

- Use an `auth.operators` Bearer credential to manage `/internal/v2/management/product-sources` and `/internal/v2/management/plans`. Plan and registration edits carry the current revision. List a plan's Runs at `GET /internal/v2/management/plans/{id}/runs`.
- Register source endpoints with a configured `credential_ref` from `auth.source_credentials`. Each credential has a private `origin` (scheme, host and optional port); Center uses it only for endpoints on that origin. Use `POST /internal/v2/management/product-sources/sync/{provider}` for an explicit full fetch. The current source contract accepts one JSON document containing all `app_ids` or `urls`. Response size and member count are bounded. A failed fetch retains the last valid inventory.
- Use `POST /internal/v2/management/plans/{id}/run` for a full manual Run. The Center synchronizes its Provider, freezes the deduplicated source set and prepares the Work for the configured scopes.
- Set a product credential name to `<product_key>/<region>` under `auth.products`. Request `GET /internal/v2/results/{provider}/snapshot`, following `next_page` with the `page` query parameter. After the snapshot, poll `GET /internal/v2/results/{provider}?after=<cursor>`. Persist the returned cursor with the product changes. A 410 response requests a fresh snapshot.
- Manage buffer retention with `GET` and `PUT /internal/v2/management/result-retention`. The update takes the current revision and `buffer_days`. Center removes expired results in bounded batches, preserving current values.

## Verify the change

Use `task check` for native build, tests and both SQL generations. Run the Center round trip against a migrated disposable PostgreSQL database on loopback whose name ends in `_native_test`.

```powershell
go test -count=1 -v ./internal/center -args -v2-config <disposable-center-yaml>
```

The native test starts the Center HTTP listener and simulates two product endpoints. It exercises the collection lease and submission services with a synthetic Provider response, then reads the sample through the product HTTP API. Worker process and third-party network verification are separate.

The V2 Worker listener and its database-managed node and rate policy are pending. For this implementation checkpoint, `v2 serve` runs the development Center and the existing `serve` and `worker` commands remain on V1. Remove the transitional command split when the new Worker path passes end-to-end acceptance.
