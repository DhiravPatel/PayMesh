// Package disputes ingests provider disputes and serves the dispute API (spec 03 §3.13,
// 04 §4.9, 08 §8.3):
//
//	GET  /v1/disputes                 GET /v1/disputes/{id}
//	POST /v1/disputes/{id}/evidence   {file_ids, file_types, evidence, submit, handled_externally}
//	POST /v1/disputes/{id}/accept     {handled_externally}
//
// PayMesh ingests and normalizes; it never adjudicates. Provider facts arrive as
// sdk.ObsDispute observations from verified webhooks (Apply) and from the daily per-dispute
// refresh through the adapter's DisputeProvider.GetDispute. Each state change runs through
// statemachine.DisputeTransition and emits dispute.created / dispute.updated /
// dispute.closed in the same transaction (REQ-WHO-001).
//
// Wiring:
//
//	svc := disputes.New(disputes.Config{DB: database, Registry: reg, Files: fileStore, Log: logger})
//	svc.Routes(mux)          // API process: the authenticated /v1 mux
//	svc.Register(runner)     // worker process: dispute.sync and dispute.reminder jobs
//	// inbound webhook worker: for o.Kind == sdk.ObsDispute call svc.Apply(ctx, conn, o);
//	// ErrUnmatched is retried a bounded number of times like payments.ErrUnmatched.
//
// Jobs (scheduled per dispute in the transaction that creates or changes it):
//   - dispute.sync: refreshes an open dispute from the provider once a day (08 §8.3 "polled
//     daily") and shortly after an answer whose outcome is unknown;
//   - dispute.poll, dispute.list: every 6 hours, the disputes of the last 30 days of providers
//     that can list them, for webhooks that never arrived;
//   - dispute.reminder: emits dispute.evidence_due_soon 7, 3 and 1 days before
//     evidence_due_by while a response is still needed (08 §8.3 alerts).
package disputes
