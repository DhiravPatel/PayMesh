# PayMesh load tests (k6)

[k6](https://k6.io) scripts for the load profiles in spec section 12.6. Every published performance number must
come from these profiles, recorded with its hardware, configuration and dataset. `tools/loadtest` runs the same
profiles without k6; its results are in [performance](../../../docs/operations/performance.md).

| Profile | Script | Mix | Default duration | Reports | Pass criteria (thresholds) |
|---|---|---|---|---|---|
| Steady | `steady.js` | 70% create (sandbox, 300 ms provider latency), 20% get, 10% refunds; sandbox sends a provider webhook for each payment | 1 h | p50/p95/p99 per endpoint; PayMesh-added create latency; server CPU, memory, goroutines and DB pool from `/metrics` | 5xx < 0.05% (availability SLO); added create latency p95 < 50 ms and p99 < 150 ms (spec 15.2) |
| Burst | `burst.js` | Steady mix, 10x the rate for 60 s (minutes 4 to 5) | 10 min | error rate, 429 count, `paymesh_jobs_pending` over time, recovery time | 5xx < 0.1%; backlog back to baseline within 300 s after the burst |
| Provider outage | `provider-outage.js` | Primary sandbox connection returns 503 for 5 min (minutes 5 to 10) | 15 min | breaker open time, failover share, failovers and blocked failovers | **0 double payments** (at most one succeeded attempt per payment) |
| Slow provider | `slow-provider.js` | Provider latency p50 300 ms, p99 9 s | 30 min | create latency, goroutines, DB pool | goroutine growth after warm-up < 200; create p99 < 15 s (bounded by PayMesh timeouts) |
| Webhook storm | `webhook-storm.js` | Each provider webhook delivered 5 times concurrently | 15 min | ack latency, dedupe counts | ack p99 < 2 s; 2xx > 99.9%; at least 99% of the extra copies deduplicated; no payment processed twice |

## Prerequisites

1. **A test environment only.** The scripts refuse any key other than `sk_test_...`. Run them against a dedicated
   installation, never against one that serves live traffic.
2. Install k6 0.52 or later.
3. Set up PayMesh with the sandbox enabled. The quickest way is the Compose stack
   ([deploy/compose/README.md](../../../deploy/compose/README.md)) followed by `paymesh init`. Its test secret key
   needs these scopes:
   - `payments:write`, `payments:read`, `refunds:write`;
   - `connections:write` and `routing:write` for `PAYMESH_LOAD_SETUP=1` or `OUTAGE_MODE=profile`.
4. UPI collect: the scripts pay with `{"type":"upi","upi":{"flow":"collect","vpa":"success@sandbox"}}`, which the
   sandbox approves without a browser. The routed connection must declare `upi.collect`, and the tenant must have
   collect enabled. Otherwise, set `PAYMESH_VPA` to another magic VPA or change `method` in `lib/paymesh.js`.
5. Server-side measurements scrape `PAYMESH_METRICS_URL` (default `<base>/metrics`). Operators normally block
   `/metrics` at the proxy, so run k6 inside the private network, point it at the pod or container port, or set
   `PAYMESH_METRICS_URL=` (empty) to skip the server-side thresholds.

## Fixtures

With `PAYMESH_LOAD_SETUP=1`, `setup()` creates:

- two sandbox connections, each with a simulated provider profile (spec 12.2.3: `latency_p50`, `latency_p99`,
  `error_rate_5xx`, `webhook_duplicate_rate`, ...);
- a UPI priority routing policy `[primary, secondary]` with failover enabled, which it activates.

Without that setting, the scripts use the tenant's existing routing. In that case:

- configure the sandbox profile yourself;
- pass connection IDs where needed with `PAYMESH_PRIMARY_CONNECTION_ID` and `PAYMESH_SECONDARY_CONNECTION_ID`;
- pass the sandbox webhook secret for the webhook storm with `PAYMESH_SANDBOX_WEBHOOK_SECRET`.

Fixtures are not deleted afterwards, so each run creates new connections and policies. Use a throwaway tenant.

## Running

```sh
export PAYMESH_BASE_URL=http://localhost:8080 PAYMESH_SECRET_KEY=sk_test_...
export LOAD_HARDWARE="api 2x(4 vCPU, 8 GiB), worker 2x(4 vCPU, 8 GiB), PostgreSQL 16 8 vCPU/32 GiB, k6 on c6i.2xlarge"
export LOAD_CONFIG="helm values ci/perf.yaml @ $(git rev-parse --short HEAD)"
export LOAD_DATASET="fresh database, 1 tenant, 2 sandbox connections"

k6 run -e PAYMESH_LOAD_SETUP=1 -e RATE=50 test/load/k6/steady.js
k6 run -e PAYMESH_LOAD_SETUP=1 -e RATE=50 test/load/k6/burst.js
k6 run -e PAYMESH_LOAD_SETUP=1 test/load/k6/provider-outage.js                       # magic amount 250008
k6 run -e PAYMESH_LOAD_SETUP=1 -e OUTAGE_MODE=profile test/load/k6/provider-outage.js # primary 100% 503
k6 run -e PAYMESH_LOAD_SETUP=1 test/load/k6/slow-provider.js
k6 run -e PAYMESH_LOAD_SETUP=1 test/load/k6/webhook-storm.js
```

Shorter smoke runs: `-e DURATION=2m` (steady, slow-provider, webhook-storm). Each run writes the full k6 summary plus
the metadata (`LOAD_HARDWARE`, `LOAD_CONFIG`, `LOAD_DATASET`, profile parameters) to
`test/load/k6/results/<profile>-<timestamp>.json`, a path that is git-ignored. Run k6 from the repository root,
or set `RESULTS_DIR`.

| Variable | Default | Used by |
|---|---|---|
| `RATE` | steady and burst 50/s, outage 30/s, slow 20/s, storm 10 payments/s | all |
| `DURATION` | profile default | steady, slow-provider, webhook-storm |
| `PROVIDER_LATENCY_MS` | 300 | steady (fixed sandbox latency subtracted to get PayMesh-added latency) |
| `BURST_MULTIPLIER` | 10 | burst |
| `OUTAGE_MODE` | `magic` | provider-outage (`magic` or `profile`) |
| `VERIFY_SAMPLE` | 0.2 | provider-outage: share of settled payments re-read with `expand[]=attempts` |
| `DUPLICATES` | 5 | webhook-storm |
| `MAX_GOROUTINE_GROWTH` | 200 | slow-provider |

## How each profile measures what spec 12.6 asks for

**PayMesh-added latency** (steady). Spec 15.2 defines it as total time minus provider call time. The fixture pins
the sandbox provider latency (`latency_p50 = latency_p99 = PROVIDER_LATENCY_MS`), so
`paymesh_added_create_ms = create duration - PROVIDER_LATENCY_MS`. To cross-check on the server side, compare
`paymesh_http_request_duration_seconds` with `paymesh_provider_request_duration_seconds`, or use traces.

**Provider outage.** There are two modes:

- `OUTAGE_MODE=magic` (the default). Payments created during the window use amount `250008` ("provider 503
  definitive, not processed"). Magic amounts apply to every sandbox connection, so these payments fail over and
  then end `failed` (`provider_unavailable`). This mode exercises:
  - breakers;
  - failover on a definitive, not-processed failure;
  - the no-double-payment invariant.
- `OUTAGE_MODE=profile`. The primary connection's profile is patched to `error_rate_5xx: 1.0` for 5 minutes. Traffic
  keeps normal amounts, so `failover_share` (payments with more than one attempt) and the success rate during the
  window are meaningful.

In both modes, the `verifier` scenario re-reads settled payments with their attempts and fails the run on any
payment with more than one succeeded attempt. Breaker open time is sampled from
`paymesh_breaker_state == 2` every 5 s.

**Webhook storm.** Each iteration does three things:

1. It creates a payment with amount `...13`, for which the sandbox never sends a webhook (spec 12.2.2).
2. It reads the attempt's `provider_payment_id`.
3. It sends the same signed sandbox webhook 5 times in parallel (`http.batch`) to `/hooks/sandbox/{connection_id}`.

The signature is `PayMesh-Sandbox-Signature: v1=<hex HMAC-SHA256(secret, ts + "." + body)>` with
`PayMesh-Timestamp`. Dedupe correctness comes from the `paymesh_inbound_webhooks_total{outcome}` deltas. The
expected ratio is 1 `ok` to 4 `duplicate`. The script also re-reads a sample of payments to confirm that none was
applied twice. The webhook body shape is an assumption about the sandbox adapter (see the header of
`webhook-storm.js`).

**Slow provider.** Arrival-rate executors keep offering load while responses are slow. A healthy server shows the
following:

- `go_goroutines` stays flat after the 5-minute warm-up;
- `paymesh_db_pool_in_use` is bounded;
- create latency is capped by PayMesh's provider timeout.

If k6 reports dropped iterations, k6 itself has reached `maxVUs`. That points to missing backpressure in PayMesh
only when the server-side metrics also grow.

## Files

- `lib/paymesh.js` contains the API helpers:
  - idempotency keys (UUID v4) on every mutating call;
  - the `PayMesh-Version` header;
  - the `paymesh_5xx` availability rate;
  - sandbox magic amounts;
  - V1 signing.
- `lib/prom.js` contains the Prometheus text scraper and snapshot or delta helpers.
- `lib/setup.js` contains the optional fixtures: sandbox connections and the routing policy.
- `lib/summary.js` contains the `handleSummary` output: text plus JSON with metadata.
