# Performance

What one PayMesh process handled in the load tests of December 2026, and what to take from it when
you size an installation. The objectives are those of the [SLO page](slo.md).

## Results

Apple M4 laptop (10 cores, 24 GB, on battery), with PayMesh, PostgreSQL 18 with its default
settings, the load generator and everyday desktop programs on the same machine. One process in
`all` mode with 20 database connections. The database held 1 million payments from the last twelve
months (4.4 GB). The simulated provider answered in 300 ms; "added" is the total time minus that.

| Profile | Load | Result |
|---|---|---|
| Steady | 50 requests/s for 8 min: 70% create, 20% read, 10% refund | Added latency p50 22 ms, p95 42 ms, p99 98 ms. Reads p99 11 ms. Events delivered: p99 1.4 s |
| Burst | 20/s for 3 min, with 200/s in between | No errors. Create p99 1.1 s, events p99 8.6 s. No backlog at the end |
| Provider outage | 20/s for 6 min, primary provider failing for part of it | All 1,700 payments made during the outage went through the second provider |
| Slow provider | 20/s for 3 min, provider p99 9 s | Other payments were not slowed: create p95 323 ms |
| Webhook storm | 20 payments/s for 2 min, each provider webhook sent 5 times at once | Acknowledged: p99 5 ms. All 9,596 extra copies recognised |

There were no server errors in any run, and no payment was captured twice (2,000 checked per run).

These runs are short and on one machine. They are not a capacity promise for your hardware, and
longer runs on separate servers have not been done.

## Keep the database close

Creating a payment takes about 45 round trips to PostgreSQL, because each step is committed before
the next one starts. The network between PayMesh and the database therefore decides most of the
added latency. With 1.2 ms per round trip and 20 requests/s, added latency was p50 67 ms, p95 75 ms
and p99 93 ms: **the p95 objective of 50 ms was missed**.

Run PayMesh in the same availability zone as the PostgreSQL primary. Check the round trip from the
PayMesh host with `\timing` and `SELECT 1` in `psql`, and aim for 0.5 ms or less.

## Sizing

- **Start with** 2 vCPU and 4 GB for PayMesh, and the same for PostgreSQL. In the steady run
  PayMesh used about half a core, and its heap was 9 MB at the end.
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
  Otherwise you measure the limiter.
- `tools/loadtest/seed.sql` fills the database with a history of finished payments.
- Start from a fresh database for each series. Every run adds two connections, and each routing
  decision records all connections.
- [test/load/k6](../../test/load/k6/README.md) holds the same profiles for k6.
