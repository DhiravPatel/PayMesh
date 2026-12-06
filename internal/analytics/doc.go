// Package analytics maintains attempt rollups and serves the analytics admin API (spec 14
// §14.3, 04 §4.11.6): the dashboard overview, the provider comparison summary and metric time
// series.
//
// Rollups are incremental. The JobRollup cron reads attempts that ended since the
// analytics_cursor position in (completed_at, id) order and adds them to analytics_rollups at
// minute, hour and day granularity per tenant, environment, connection, method and currency;
// rollup rows and the cursor advance in one transaction, so every ended attempt is counted
// once. Latencies are kept as fixed log-scale histograms (LatencyBounds) from which p50/p95 are
// interpolated. Estimated fees use the connection's merchant-entered fee schedule
// (routing.EstimateFee).
//
// Success rates are succeeded / (ended − customer-abandoned) with a 95% Wilson interval;
// enough_data is false below 100 ended attempts (14 §14.3.2). Buckets are UTC; the overview's
// "today" starts at local midnight in the tenant's time zone. Everything is labelled as PayMesh
// records, not settlement.
package analytics
