# Harvest execution and results

Center synchronizes the complete product inventory using an origin-bound
credential. A valid list replaces membership atomically. A failed fetch keeps
the last successful list. Plans freeze normalized sources and conditions.
Scheduled, manual and prefill executions share equivalent in-flight work or
compatible results. Prefill can address a source before registration without
expanding another product's visibility.

Workers advertise their actual paths and claim work over authenticated HTTP.
Boot identity, heartbeat, egress ownership and Work lease generation fence
execution. Acquisition records actual worker, egress, timing and outcome.
Center validates submissions and commits accepted sections, settlement and
receipt together. Retried receipts do not apply results twice.

## Quota and routing

Markets and languages are independent of product region and physical egress.
Steam uses the configured INTL set. Web content can use Auto. A fixed Web
region or set constrains retries. Recent success influences route selection.
Denial, throttling, certificate validation and Robots retain their own semantics.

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
| Steam Assets | StoreBrowse app assets and official image variants. |
| Steam Events | Localized Store Events articles and interactions keyed by announcement GID. |
| Steam Players | Steam Web API current players. Each live hourly slot stands on its own, including a reported zero. |
| Web HTTP | HTTP status, bounded HTML head metadata, icon references, technologies and compatible TLS evidence. Scoped requests respect Robots. |
| Web DNS | Public DNS observations by record family. |
| Web TLS | Actual public endpoint certificate observation. Compatible HTTP evidence can satisfy the work. |
| Web RDAP | IANA bootstrap selects the appropriate registration registry. |

The static Provider definitions own source and condition normalization, request
class, maximum use, execution and result section coverage. The egress
session mediates upstream traffic. A bounded HTML body can still yield valid
head, HTTP or TLS evidence. Unobserved fields retain their last known good values.

## Evidence retained by consumers

Steam Details and StoreBrowse are complementary. Details retains presence of
release, compatibility and price fields along with the store's screenshot and
movie links. StoreBrowse retains distinct original and 2× artwork slots. A
movie can supply MP4, WebM, DASH or HLS without having to supply all of them.
The Store Events projector distinguishes article evidence from interaction
counts and identifies real language independently of requested localization.

Web follows bounded same-site and canonical redirects and verifies public
addresses on each network hop. HTML title, descriptions, icon references and
Open Graph metadata can survive a truncated response. TLS reuse requires
compatible observed geography. The proxy byte cap is a local transport
resource limit, separate from upstream request budgeting.

## Persistence

The result store holds latest evidence, content addressed by semantic hash and
a bounded change buffer. Snapshot pagination produces a consistent boundary for
incremental polling. Membership changes and aged-out cursors trigger a new
snapshot. GoFurry projects results and applies its regional cursor in a single
transaction. Admin owns operator identity, CSRF and audit, then forwards
supported operations to Center.
