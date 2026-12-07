# Runbook: spike in unknown outcomes

Many attempts are in `unknown`: PayMesh sent the request but cannot tell whether the provider
processed it (timeouts after write, connection resets, unparseable responses, crashes).

## Detection

- Alert `PayMeshUnknownOutcomesHigh` (more than 10 `paymesh_attempts_unknown` at one provider for
  15 min). The gauge leaves out attempts in manual review (no answer after 7 days of inquiries).
- `paymesh_provider_errors_total{class="timeout"}` rising.
- `paymesh_unknown_resolution_seconds` p99 growing; SLO "99% resolved within 15 min" burning.
- Dashboard Home "unknown outcomes" counter; payments with `outcome_uncertain: true`.

## Severity

- SEV-3 when unknowns resolve within the 15-minute SLO.
- SEV-2 when resolution backs up or one provider is affected broadly.
- SEV-1 if unknowns older than 24 h accumulate (customers may be charged without fulfilment).

## Immediate containment

1. Check egress and network from PayMesh to the provider: `paymesh connection validate
   <conn_...>` (calls the provider with the stored credentials from the API process), DNS,
   NetworkPolicy/firewall changes, proxy, NAT gateway saturation. `paymesh doctor` checks the
   clock skew but does not test provider connectivity.
2. Check the provider status page and `paymesh_provider_request_duration_seconds` (slow provider
   vs network).
3. **Do not reduce adapter deadlines** mid-incident: shorter deadlines create more unknowns.
4. **Do not force failover** for unknown attempts. The failover procedure blocks it by design
   (06 §6.9.3 step 2); do not work around it with manual new payments for the same order unless
   the merchant accepts the double-charge risk.
5. If the provider is down, let the breaker open (see [provider-outage](provider-outage.md)) so
   new payments route elsewhere.

## Data to preserve

- List of unknown attempts (`GET /v1/payments?outcome_uncertain=true`) with timelines.
- Provider error classes and latency histograms for the window.
- Network evidence (DNS, connect errors, proxy logs).

## Communication

- Merchants: payments show `processing` with `outcome_uncertain: true`; they must wait for the
  final webhook and not ask customers to pay again.
- Provider: ticket with timestamps and our provider references (attempt IDs).

## Recovery

1. Ensure workers are running and not backlogged: `paymesh_jobs_pending{kind}`; scale workers if
   status-inquiry jobs queue up (per-connection poll budgets prevent starving real traffic).
2. When the provider is reachable, accelerate resolution for important payments with
   `POST /v1/payments/{id}/sync` / `paymesh payments sync <id>` (1 per payment per 10 s).
3. Refunds stuck in `unknown`: `POST /v1/refunds/{id}/sync`. The reservation is kept until resolved.
4. After 24 h unresolved, attempts are flagged for manual review (`manual_review_required` alert
   after 7 days per schedule). Resolve with provider evidence via reconciliation, never by editing
   rows.

## Reconciliation

- Run `POST /v1/admin/reconciliation/runs` for the affected connections and period; `status_mismatch`
  and `missing_in_paymesh` items linked to unknown attempts resolve them through the state machine
  with `source = reconciliation`.
- Remaining items: `POST /v1/admin/reconciliation/items/{id}/resolve` with `link_to_attempt` and a
  note.

## Post-incident review

- Count of unknowns, resolution time distribution by `source`.
- Root cause (network, provider, PayMesh crash). If PayMesh crashed mid-call, check operations
  recovery (03 §3.9) behaved: no resend of non-idempotent creates.
- Did any merchant create duplicate payments while waiting? Improve merchant guidance if so.
