// Package retention enforces the data retention defaults of 15 §15.8 for the data owned by
// the reporting packages and a few shared stores.
//
// An hourly job (retention.purge) deletes, across all tenants, in batches of
// Config.BatchSize rows (DELETE ... WHERE id IN (SELECT ... LIMIT n)) so that no statement
// holds long locks or produces a large WAL burst:
//
//   - request_logs older than 7 days;
//   - expired idempotency records (idempotency.Purge) and expired or revoked sessions
//     (auth.PurgeSessions);
//   - exports past expiry (marked expired) and expired files with their chunks, plus chunks
//     of abandoned streamed writes;
//   - reconciliation provider records, closed items and their runs older than 2 years (open
//     discrepancies are kept);
//   - analytics rollups: minute rows after 7 days, hour and day rows after 25 months;
//   - simulated provider state of the test environment (sandbox_webhooks after 30 days,
//     settled sandbox_objects after 90 days);
//   - checkout sessions that expired or were cancelled without any payment, 30 days after
//     their expiry.
//
// Payments, attempts, refunds, disputes, events, webhook deliveries, inbound payloads and
// audit events are retained by their owning packages. A sweep stops after Config.Budget and
// the next sweep continues.
package retention
