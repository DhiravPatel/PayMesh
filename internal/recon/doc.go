// Package recon implements reconciliation (spec 08 §8.4–8.12, 04 §4.11.5): runs that pull
// provider transactions (adapter TransactionLister, plus settlements when the adapter is a
// SettlementReporter) or import an uploaded report file, normalize them into recon_records,
// match them against PayMesh attempts and refunds, and record one reconciliation item per
// subject with an outcome from the 08 §8.7 catalogue.
//
// A run executes as a job (JobRun). Ingestion is checkpointed per provider page in the same
// transaction as the records it wrote, so a restarted or time-sliced job resumes where it
// stopped; record upserts are idempotent by (connection_id, source, source_key). Matching runs
// once all records are in; if it is interrupted it is redone from scratch for the run.
//
// Matching uses keys in priority order — our provider_reference, then the provider payment or
// refund id — and never amount and date alone (08 §8.7). Allowed outcomes are auto-resolved
// through the payments state machine (observations with source = reconciliation): verified
// provider outcomes for attempts PayMesh considers in flight or unknown, late successes, and
// final provider states of in-flight refunds. Manual resolutions (08 §8.10) are audited and, when
// they imply a state change, submit an observation with source = manual; they never edit
// payments directly.
//
// Items carry a subject (attempt, refund or provider record). When a later run classifies the
// same subject, open items of earlier runs are closed with resolution "superseded", so report
// lag and the weekly re-run do not duplicate the discrepancy queue.
//
// Runs are scheduled daily per connection at the tenant's local reconciliation time (default
// 06:00 in the tenant time zone) for the previous UTC day, plus a weekly re-run (Sundays) of the
// past 14 days (08 §8.8). Run periods are whole UTC calendar days; period_end is inclusive.
package recon
