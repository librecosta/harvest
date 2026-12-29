# Product collection requests

A product sends its product Bearer credential to `/internal/v2/product`.
Manual and initial acquisition require active membership. Prefill accepts an unregistered
Steam AppID or public Web origin. Only the registered requester can access it.

- `POST /:provider/collection-requests` sends `source_keys` and optional `kinds`.
  Use `execution: "prefill"` for a new draft and `refresh: true` for a fresh
  request. Steam prefill defaults to details and Web prefill uses HTTP Auto.
  Request `["steam.details", "steam.links"]` for both localized details
  and one language-independent store page per AppID. A page normally costs one
  Storefront request. Reserve at most two for a single HTTPS redirect
  to a slug on the same store origin and AppID. Each hop is metered. It is also available on manual refresh,
  never in a plan or initial acquisition. Only the developer website and
  social anchors are returned in `store_links`. An intact empty panel has
  `links: []`. Age or login gates report `upstream_blocked`. Other redirects
  and malformed panels are failures and do
  not replace prior evidence. No outbound destination is followed.
  Use `manual` for an operator refresh and `initial` after registration.
  All three share the limit of 60 requests per product source per rolling
  hour, with at most 40 source keys per request. Callers cannot set a priority.
- `GET /:provider/collection-requests/:id` returns per-source states.
- `GET /steam/collection-progress?sources=440,620` returns the latest retained
  initial or manual request per active AppID, kind and history mode. Shared
  work follows the original result position. Compare each completion with
  the consumer's committed membership version and result position.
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

## Initial admission

For `initial` only, include `source_versions`, a map from each canonical
source key to a positive, monotonically increasing activation number.
Keep that number stable across retries. A changed source activation gets a
new number. The sorted kinds and the history, refresh and Web content flags
form the request contract. The latest receipt covers earlier claims for
the same key and contract, even across batches. An equal or older version
with a different contract conflicts. Use `manual` for an operator refresh.

Center returns HTTP 202 with `state: "accepted"` and `initial_requests`, a
map of key to original request UUID. A retry can cover several request IDs.
Only new keys need a new admission and Runs. Read a request by its UUID
for actual Work outcomes during the 24-hour retention window. Acknowledging
delivery does not certify collection or advance an event checkpoint.

## Steam coverage

Incremental Steam pages at the head include `collection_active` while
product requests run. On a membership reset with a committed baseline,
send `additions=1` alongside `resume` on every snapshot page. A nonzero
`additions_since` identifies an additive merge from that member version.
Preserve unlisted rows only in this mode. Removals, retention gaps and
ordinary snapshots still require full replacement and retained delta replay.

Initial requests obtain fresh details and prices for the new binding.
Pending plan work is shared and only matching work gets the request's
dispatch priority. Capacity, retries and hourly Players rules still apply.

For a manual or initial request containing `steam.events`, set `history: true`
to start or resume English and Simplified Chinese history. Center gives
the historical Run the `backfill` execution and a 24-hour window. Initial
requests also start an independent recent-events Run. Other on-demand
Runs keep two hours, except Players which always closes at the UTC hour.
Each page uses one Work item
and a Store request. English articles may use one additional official-feed
request for attribution. Work counts grow as pages arrive. Read
`GET /internal/v2/product/steam/event-history?source=<AppID>` with the same
product credential for per-language coverage. Only members are visible.

Each completed page commits its articles, counters and continuation together.
An anchor-only page ends the historical walk. A final recent pass catches
arrivals since page one. Ordinary refreshes start with four events and
follow a gap to the last confirmed head for a covered source. An interrupted
backfill keeps its checkpoint. Repeat the manual history request to resume it.
Completed languages are skipped when another language has an unfinished walk.
An all-expired request reports `expired` while its receipt is retained.
An invalid anchor or cycle requires a fresh walk.

Use one `steam.price` plan at the Details frequency. Keep HK as the default.
Select additional markets explicitly in that plan. Each selected market
gets one Work per AppID, using `schinese`, the INTL egress set and one
filtered Storefront request per attempt. Manual refresh follows the plan.

Supported stores are HK/HKD, TW/TWD, JP/JPY, DE/EUR, BR/BRL, TR/USD,
RU/RUB and AR/USD. The requested store identifies the observation even
when currencies match. For TR and AR, a bare US dollar format without the
regional USD suffix is insufficient evidence and fails validation.

Each Work emits only the requested price. A successful empty array or object without a price completes the work
with `price_unavailable`. The receipt covers the empty observation. It does
not replace or renew an earlier quote. Keep CN and US prices in details.
