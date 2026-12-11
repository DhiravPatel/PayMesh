# Performance

What one PayMesh process handled in the load tests of December 2026, and what to take from it when
you size an installation. The objectives are those of the [SLO page](slo.md).

## Results

Measured on 11 December 2026 on an Apple M4 laptop (10 cores, 24 GB), with PayMesh,
PostgreSQL 18 with its default settings, the load generator and everyday desktop programs on the
same machine. One process in `all` mode with 20 database connections, connecting as the restricted
[application role](database-roles.md). The database held 200,000 payments from the last twelve
months (0.9 GB). The simulated provider answered in 300 ms; "added" is the total time minus that.

| Profile | Load | Result |
|---|---|---|
| Steady | 50 requests/s for 8 min: 70% create, 20% read, 10% refund | Added latency p50 11 ms, p95 16 ms, p99 29 ms. Reads p99 4 ms. Events delivered: p99 0.7 s |
| Burst | 20/s for 3 min, with 200/s for 18 s in between | No errors. Added latency p99 0.3 s, events p99 1.7 s. No backlog at the end |
| Provider outage | 20/s for 6 min, primary provider failing for 2 of them | All 1,696 payments made during the outage went through the second provider |
| Slow provider | 20/s for 3 min, provider p99 9 s | Other payments were not slowed: create p95 326 ms |
| Webhook storm | 20 payments/s for 2 min, each provider webhook sent 5 times at once | Acknowledged: p99 3 ms. All 9,596 extra copies recognised |

There were no server errors in these runs, and no payment was captured twice (2,000 checked per
run; `paymesh verify invariants` passed on the whole database). All but the burst run were on mains
power.

**How far it goes.** The same mix, three minutes each:

| Requests per second | Added latency p95 / p99 | Events delivered, p99 | Server errors |
|---|---|---|---|
| 100 | 13 / 22 ms | 0.8 s | none |
| 200 | 19 / 32 ms | 0.9 s | none |
| 400 | **151 / 228 ms** | 53 s | none |

The limit of this set-up lies between 200 and 400 requests/s. Two things seem to give out first:

- **Database connections.** At 400/s all 20 were in use and requests queued for one.
- **Events to one webhook endpoint.** The test has a single endpoint, which gets at most ten
  deliveries at a time: about 550 events a second, what 160 payments a second produce. Above
  that its events arrive later and later.

At 400/s the simulated provider fell behind too, because it sends its webhooks one after another.
Three quarters of the refunds were therefore refused: their payment had not succeeded yet.

These are the results of a quiet machine on mains power, and the best of several. Earlier the same
day, on battery and with other programs busy, 50 requests/s missed the p99 objective in four runs out
of four (270 ms to 2.5 s); the December 8 build, run beside it, missed it as well (503 ms). At 300
requests/s events arrived minutes late, and at 400/s (with 30 connections) 1.4% of the requests got
`503 service_unavailable`.

The hosted checkout was paid by 40 customers a second for a minute (create a session, choose UPI
on the page, approve): all 2,401 payments completed.

These runs are short and on one machine. They are not a capacity promise for your hardware, and
longer runs on separate servers have not been done. In an earlier burst, while other programs kept
the laptop busy, 29% of the requests were refused with `503` and some waited 40 s. The same burst
passed later.

## Keep the database close

Creating a payment takes about 45 round trips to PostgreSQL, because each step is committed before
the next one starts. The network between PayMesh and the database therefore decides most of the
added latency. With 1.2 ms per round trip and 20 requests/s, added latency was p50 67 ms, p95 75 ms
and p99 93 ms: **the p95 objective of 50 ms was missed**.

Run PayMesh in the same availability zone as the PostgreSQL primary. Check the round trip from the
PayMesh host with `\timing` and `SELECT 1` in `psql`, and aim for 0.5 ms or less.

## Sizing

- **Start with** 2 vCPU and 4 GB for PayMesh, and the same for PostgreSQL. In the steady run
  PayMesh used about a fifth of a core, and its heap was 9 MB at the end.
- **Disk**: plan 5 GB per million payments, plus room for backups and WAL.
- **Connections**: each process uses up to `PAYMESH_DATABASE_MAX_CONNS` + 4. Keep the sum over all
  processes below PostgreSQL's `max_connections`.
- **More load**: raise `PAYMESH_DATABASE_MAX_CONNS` when `paymesh_db_pool_wait_seconds_total` grows,
  then run separate `api` and `worker` processes.
- **Overload**: when requests wait 2 s or longer for a database connection, `/v1/*` answers
  `503 service_unavailable` with `Retry-After: 1`. Nothing was done, so a retry with the same
  idempotency key is safe. Provider webhooks and payment pages are still served.

## Run the tests yourself

Use a throwaway installation: the tool creates connections, a routing policy and payments.

```sh
export PAYMESH_SECRET_KEY=sk_test_...
go run ./tools/loadtest -base http://localhost:8080 -profile steady -rate 50 -duration 10m -out results
```

- Profiles: `steady`, `burst`, `outage`, `slow` and `storm`. The command fails when a run misses an
  objective.
- Raise the API rate limits first (`PAYMESH_RATE_LIMIT_WRITE_RPS` and the related settings).
  Otherwise you measure the limiter. The hosted pages have their own limits per address, which are
  not configurable: test them from several addresses, or send `X-Forwarded-For` through a proxy
  listed in `PAYMESH_TRUSTED_PROXIES`.
- A laptop that sleeps, or works hard on something else, during a run spoils it: repeat the run.
- `tools/loadtest/seed.sql` fills the database with a history of finished payments.
- Start from a fresh database for each series. Every run adds two connections, and each routing
  decision records all connections.
- [test/load/k6](../../test/load/k6/README.md) holds the same profiles for k6.
