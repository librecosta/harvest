# Harvest V2-D-R2 acceptance

## Original Web HTTP run

The 2026-12-02 20:00 run `01a236a0-3c3f-7bdf-ba62-09bfd3be2bca` had 32 sources, 64 work items, 49 completed (26 reused), 14 partial and one failed. It made 41 accounted requests, all on `dev-cn-worker-01` through `dev-cn-direct` (CN). The healthy HK/INTL node had Steam policies only.

Times in this table are Asia/Shanghai. The grant time is the booking time and the response time is the timestamp of the retained HTTP observation. The original grant schema has durations and settlement times but does not have wire start/finish timestamps.

| Source | Scope | Grant booked → old cutoff | Response time and evidence |
| --- | --- | --- | --- |
| anthrocon.org | CN / Auto | 20:00:01.811 → 20:01:00 / 20:02:01.330 → 20:02:59.482 | 20:00:06.387 / 20:02:05.108, HTTP 308 to www, not followed |
| anthronewengland.com | CN / Auto | 20:00:02.102 → 20:01:00 / 20:02:01.689 → 20:03:00 | 20:00:07.568 / 20:02:04.966, HTTP 301 to www, not followed |
| furryfursuit.com | CN / Auto | 20:00:07.916 → 20:01:00 / 20:02:06.821 → 20:03:00 | 20:00:09.010 / 20:02:09.317, HTTP 403, both `upstream_auth` |
| furryguides.com | CN | 20:00:39.882 → 20:01:00 | 20:00:41.803, HTTP 200, 257,762 bytes read, metadata unavailable |
| furscience.com | CN | 20:00:40.143 → 20:01:00 | 20:00:44.110, HTTP 200, 179,960 bytes read, metadata unavailable |
| go-furry.com | CN / Auto | 20:00:44.774 → 20:01:00 / 20:02:07.280 → 20:03:00 | 20:00:45.775 / 20:02:08.230, HTTP 200, 524,288-byte read cap on both |
| infurnity.com | CN | 20:00:49.911 → 20:01:00 | 20:00:51.024, HTTP 301 to www, not followed |
| infurnity.com | Auto | 20:02:40.231 and 20:02:56.866 → 20:03:00 | No HTTP response. TCP took 12,000 ms and then 2,786 ms. Second attempt settled at 20:02:59.987 against the old quota cutoff. |
| www.fursuitcommissions.com | CN | 20:00:53.095 → 20:01:00 / 20:01:20.147 → 20:02:00 | 20:00:59.012, HTTP 200, body interrupted at the cutoff after 72,000 bytes. Retry at 20:01:24.565 read all 360,295 bytes, metadata unavailable. |
| www.go-furry.com | CN / Auto | 20:00:53.417 → 20:01:00 / 20:02:40.624 → 20:03:00 | 20:00:55.087 / 20:02:45.270, HTTP 301 to the apex, not followed |

The three complete HTTP 200 bodies had no retained tokenizer or character-decoding error. Their old metadata failure cannot be attributed to a network fault from the available records. The old HTTP reuse query could also accept a complete HTTP transfer with no matching usable HTML.

## Changes and development configuration

- Migration 14 adds a grant's `request_until` and bounded diagnostic data. A grant books potential starts in the active policy and shared quota windows. The Worker admits only before their earliest cutoff. Started requests remain in flight and hold concurrency through settlement or execution expiry. The Work lease is 150 seconds, so a valid 120-second policy can run inside a 60-second quota window. Worker heartbeat revocation, the Work deadline and the individual request context still cancel network work.
- Auto can use the configured CN and HK paths. The added `dev-hk-mihomo / web_http` policy uses 12 requests per 60 seconds, burst 2, concurrency 1, 12-second timeout, at most two attempts, 2-second retry delay and 30-second cooldown. The existing CN and Steam policies and the two Web HTTP plan scopes were kept. Fixed CN work uses CN and cannot reuse HK reachability.
- Web HTTP retains bounded HTTP and HTML evidence independently. The wire and decoded limits are 512 KiB, the response header limit is 16 KiB and there are at most three redirects. The tokenizer can read a large inline token within the already bounded HTTP prefix. Retained metadata records full Head or a partial prefix. A prefix updates observed fields and preserves unobserved prior fields. Reuse requires a compatible 2xx response and usable metadata from the same observation.
- Redirects allow HTTP-to-HTTPS and the exact apex/WWW alias, with independent public-address validation on each hop. Literal address pinning, family interleaving and up to six vetted candidates protect the same request budget. Proxied Web HTTP uses TLS-verified DNS over its selected proxy path. Destination TLS failures, explicit upstream denials, and throttling retain their original classification.
- `GET /internal/v2/management/runs/{id}/work` and the corresponding authenticated Admin route expose source filtering, issue filtering and cursor pagination. The run sheet shows work scope, actual Worker and exit, request and authorization times, HTTP status, failure stage, retries, and observed result sections. Each item returns at most 16 retained grants. Historical grants can lack diagnostics.

## Real development verification

The Windows-native Center and two Workers were connected to the existing `harvest_dev`, migrated from 13 to 14. A pre-migration dump was restored and checked at version 13 on an isolated loopback PostgreSQL instance. GoFurry CN and Admin continued using their own databases.

The full planned-scope check `01a2375b-1dd6-776b-8997-7adf95168bad` ran at 23:24–23:29 on 2026-12-02. It processed all 64 work items for the same 32 sources, with 58 completed, 6 partial, no failed or expired work and 55 accounted requests. The 55 requests include additional followed redirects. Fixed CN had 29 successes and three partials, used 39 requests and stayed entirely on CN. Auto had 29 successes (23 reuses) and three partials, with 16 requests on HK. Separate Auto prefill runs made actual requests on both CN and HK.

- `go-furry.com` and its WWW alias completed in both scopes. The HK 200 response to the apex reached the 512 KiB budget and still supplied usable Head metadata. The fixed CN response to the apex reached its configured 12-second body timeout and retained the acquired Head.
- `anthrocon.org` and `infurnity.com` completed both scopes after their canonical redirects. `furryguides.com` and `www.fursuitcommissions.com` also supplied usable metadata. GoFurry CN received the resulting HTTP, HTML and applicable TLS sections while retaining the existing published editorial localizations.
- Three admitted CN requests finished after quota rollover. `www.fursuitcommissions.com` started at 23:27:53.595, passed the 23:28:00 quota cutoff and ran to its **12-second** request limit at 23:28:05.595. The 200 response and Head were retained. `www.eurofurence.org` retained its HTTP 302 after rollover, deferred its next hop, and completed on the same Work's second grant. `furry.tw` finished a successful request after the cutoff.
- `www.wolvden.com` logged an HK DNS transport failure and was requeued. Its Auto item finished by reusing an independently obtained compatible response in the same run. `furscience.com`'s fixed CN work exhausted two attempts and retained the prefix acquired from its HTTP 200 response. Controlled tests also verified two Workers taking over a Work, fixed scope fencing and retry exhaustion.
- The six partials were four bounded HTML prefixes, one CN body timeout with usable partial metadata and one CN HTTP 403. The independently planned Auto observation for `furryfursuit.com` returned HK HTTP 200 with a prefix. The CN 403 did not trigger a route retry and remained a CN denial.
- After the full run exposed oversized inline tokens, the final bounded tokenizer was exercised in a targeted Auto prefill, Run `01a23761-ff33-7b45-8e18-d608b762a8dd`. Both `anthronewengland.com` (CN) and `furscience.com` (HK) completed. This follow-up did not alter the earlier full-run counts.
- Steam AppID 550 completed both market/language requests on HK/INTL in Run `01a23762-008b-7d61-8772-c47d39311048`. The 22:00 and 23:00 Players slots in the actual development database both completed 31/31. A same-slot manual request after the R2 restart for AppID 1260320 reused the HK sample without a new request. The native Worker/shared-budget tests independently covered the Players execution path and hourly scheduling.

## Native checks

Harvest passed `task check` with Goose validation and SQLC diff, the two-native-Worker run, the shared-budget/Players regression, source-routing and on-demand sharing checks, and tests for cross-window admission, bounded HTML, dual-stack fallback and cancellation. The routing and sharing tests ran on separate fresh loopback databases because the combined Center fixture run has competing plan and fixture data. Admin passed API checks, typecheck, the embedded build and four Edge Playwright scenarios. The authenticated Admin browser check used the actual Center to inspect the full run's HK metadata and the fixed CN quota rollover.
