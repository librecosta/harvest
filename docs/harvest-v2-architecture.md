# Harvest execution and results

Center synchronizes the complete product inventory using an origin-bound
credential. A valid list replaces membership atomically. A failed fetch keeps
the last successful list. Plans freeze normalized sources and conditions.
Scheduled, initial, manual and prefill executions share equivalent in-flight work or
compatible results. Prefill can address a source before registration without
expanding another product's visibility.

Workers advertise their actual paths and claim work over authenticated HTTP.
Boot identity, heartbeat, egress ownership and Work lease generation fence
execution. Acquisition records actual worker, egress, timing and outcome.
Center validates submissions and commits accepted sections, settlement and
receipt together. Retried receipts do not apply results twice.

## Quota and routing

Each egress group and request class has a persistent eight-grant cycle.
Prefill has alternate turns. Manual refresh, initial acquisition, scheduled
work and history backfill each have one of the other turns, in that order.
An empty turn goes to the highest eligible class. Players uses the Web API
sampling class, first on unreserved turns and throughout the final two
minutes of its UTC hour. Within a class, the longest unserved Run goes
first. A pending prefill can promote its exact shared Work.

Center checks ready paths and remaining requests before selecting a Run.
Reservation rechecks budgets under lock. Only committed grants advance the
cycle. No claim cancels active work. A reserved turn bounds service for
continuously eligible classes, not wall time or individual completion.

Markets and languages are independent of product identity and physical egress.
Steam uses the configured INTL set. Web content can use Auto. A fixed Web
region or set constrains retries. Recent success influences route selection.
Web 401 and 403 are observations of the individual site. A 429 stops the
current attempt and can retry after the greater of Retry-After and the policy
retry delay. Steam and other shared upstreams retain group and account
cooldowns. Cached Robots denials finish the Work without sending a request.

Transient upstream responses, resolver SERVFAIL and interrupted reads can
retry within the same Work. The next attempt observes the existing scope,
attempt limit and actual Work window. A server 5xx confirms reachability
and does not degrade the proxy. Web keeps the observed HTTP status and
usable sections from each attempt. Players retries need time left in the
original hourly slot.

The SQL ledger attributes requests to the group and shared quota windows
containing `reserved_at`. Unsettled grants count against concurrent slots
until their execution deadline. `request_until` fences new requests. A
request already admitted can finish across a quota boundary subject to its
request timeout and Work, grant and Worker authorization deadlines.
Matching routes, a temporary wait and a policy too small for the operation
are distinct outcomes. Forecasts incorporate sustainable policy capacity and
compatible reusable evidence.

## Provider operations

| Kind | Upstream evidence |
| --- | --- |
| Steam Details | AppDetails yields presence, rich descriptions, market price, screenshots and movie variants in one acquisition. |
| Steam Price | Filter AppDetails to `price_overview` for each selected store. Check the exact AppID and the store currency. Missing fields do not imply a free game. |
| Steam Assets | StoreBrowse artwork and structured language support in one request. |
| Steam Events | Localized Store Events articles and interactions keyed by announcement GID. Articles carry the Steam source URL resolved using the Store event ID or the Community announcement ID. Steam News supplements attribution for matching announcements. |
| Steam Players | Steam Web API current players. Each live hourly slot stands on its own, including a reported zero. |
| Web HTTP | HTTP status, bounded HTML head metadata, icon references resolved against the document base, technologies and compatible TLS evidence. Scoped requests respect Robots. |
| Web DNS | Public DNS observations by record family. |
| Web TLS | Actual public endpoint certificate observation. Compatible HTTP evidence can satisfy the work. |
| Web RDAP | IANA bootstrap selects the appropriate registration registry. |

The static Provider definitions own source and condition normalization, request
class, maximum use, execution and result section coverage. The egress
session mediates upstream traffic. Proxy paths resolve hostnames through
the selected proxy before dialing vetted addresses. Direct paths use the
Worker's resolver. Active proxy connection checks have a three-second
deadline and probe up to eight endpoints concurrently. A bounded HTML body can still yield valid
head, HTTP or TLS evidence. Unobserved fields retain their last known good values.

## Evidence retained by consumers

Steam Details and StoreBrowse are complementary. Details retains presence of
release, compatibility and price fields along with the store's screenshot and
movie links. A movie can supply MP4, WebM, DASH or HLS independently.
StoreBrowse returns separate `assets` and `languages` sections from one GetItems
request. The former retains original and 2× artwork slots. The latter carries
the app ID, `store_browse` source and numeric language rows with explicit
interface, subtitles and full audio flags. Missing flags, ambiguous IDs and
empty tables cannot replace previous evidence. Either section can succeed
independently. The request language describes the storefront, not support.
The Store Events projector distinguishes article evidence from interaction
counts and identifies real language independently of requested localization.
Legacy Store announcements can have an explicit zero event GID and a boolean
publication flag. Their positive announcement GID and language identify the
article.
A rejected or truncated page with valid articles is partial and publishes
those articles. A page with no valid articles and parse errors fails. An
explicitly empty page is confirmed empty and leaves earlier articles intact.
Assets, media and rich details retain their incompleteness in the payload.
A partial observation can establish current evidence and is also available
incrementally. Partial evidence cannot replace complete current evidence.

Web follows bounded same-site and canonical redirects and verifies public
addresses on each network hop. HTML title, descriptions, icon references and
Open Graph metadata can survive a truncated response. TLS reuse requires
compatible observed geography. The proxy byte cap is a local transport
resource limit, separate from upstream request budgeting.

## Persistence

The result store holds latest evidence, content addressed by semantic hash and
a bounded change buffer. Snapshot pagination produces a consistent boundary for
incremental polling. Membership changes and aged-out cursors trigger a new
snapshot. A snapshot supplies current state. Its initial head is a catch-up target
when a consumer already has a committed delta cursor. The consumer sends that
cursor as `resume` on every snapshot page. Center checks the provider,
registration and position, then returns `resume_cursor` under current membership
at `resume_position`, the greater of the committed position and `retained_through`.
Only authorized members are visible on each read. A changed registration
requires a new baseline. Consumers record any lost prefix and commit each
delta page with its cursor. `head_position` is the provider head at read time.
A position difference can include entries outside a product's membership. Admin owns operator identity, CSRF and audit, then forwards
supported operations to Center.

## Shared network budgets

A network policy limits one egress group and request class. Each grant also
books against its assigned account, if any. Account windows are fixed in UTC
and a daily limit resets at midnight UTC. All classes on the account share
its balance and cooldown. Concurrency and Worker pacing remain per policy.
A Steam event page reserves up to two Storefront calls including any News
lookup. Settlement refunds only explicitly unused calls.

To change an account binding, disable the affected policies while retaining
their original accounts. Wait until active grants drain, cooldowns end and
the route has no charges in its current policy window or either account's
applicable windows. Update each policy using its latest revision and check
the bindings before re-enabling. A conflict leaves existing grants and
balances intact. Rebinding does not move past usage.
