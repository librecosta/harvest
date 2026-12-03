# Product collection requests

A product sends its regional Bearer credential to `/internal/v2/product`.
Manual acquisition requires active membership. Prefill accepts an unregistered
Steam AppID or public Web origin. Only the registered requester can access it.

- `POST /:provider/collection-requests` sends `source_keys` and optional `kinds`.
  Use `execution: "prefill"` for a new draft and `refresh: true` for a fresh
  request. Steam prefill uses details conditions and Web prefill uses HTTP Auto.
- `GET /:provider/collection-requests/:id` returns per-source states.
- `GET /:provider/collection-requests/:id/prefill` returns collected material.
- `POST /:provider/sync` refreshes that product's own inventory.

Scheduled and product runs share request conditions, work and persistence.
Web DNS uses the actual hostname. RDAP uses the ICANN registrable domain.
Sibling hostnames share the RDAP Work and content. The Results API exposes
that content under each eligible subscribed hostname, with a distinct
incremental position per delivery. Public IP origins are eligible for the
applicable HTTP and TLS operations.
Refresh cannot create a second Players sample for the same real hour.
Separate result reads are under `/internal/v2/results/:provider`, its
`/snapshot` and `/content` endpoints. Authoritative routes and DTOs live in
`internal/center/url.go`, `internal/collection` and `internal/results`.
