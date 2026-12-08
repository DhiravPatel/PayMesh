# Failover behaviour

PayMesh's first product principle is **correctness before conversion**: no routing optimisation
may risk a double charge or a lost payment. This guide explains when PayMesh moves a payment to
another provider, when it deliberately does not, and what your integration must handle as a
result.

## Vocabulary

| Term | Meaning |
|---|---|
| Retry | Resend the **same** operation to the **same** connection with the **same** provider idempotency key |
| Status inquiry | Ask the provider what happened, by the reference PayMesh sent (derived from the attempt ID) |
| Failover | Create a **new attempt** on a **different** connection |
| Unknown outcome | The provider may have processed the request, but PayMesh cannot yet confirm the result |

## Why we don't blindly fail over

"Retry on another gateway" sounds safe and is not. Consider a request to Provider A that times out:

1. PayMesh sends "charge ₹2,500" to Provider A.
2. Provider A creates the payment and asks the customer's bank to debit, but the response is lost
   on the network.
3. A naive orchestrator sees a timeout and sends the same charge to Provider B.
4. Both succeed. The customer is charged twice and has to wait for a refund.

A timeout after the request was written does not mean "failed". It means "unknown". PayMesh
therefore treats it as unknown, keeps the payment `processing` with `outcome_uncertain: true`, and
asks Provider A what happened. Only a confirmed, failover-eligible failure (or a failure that
provably happened before the request reached the provider) allows a new attempt elsewhere.

The rule, in one sentence:

> A new attempt for a payment may be created only when every previous attempt of that payment is
> in a terminal non-success state that was **confirmed**, or was a pre-send failure, and the
> failure is one the policy treats as failover-eligible.

## The decision procedure, step by step

Every time an attempt changes state, PayMesh runs the same procedure (normative version: spec 06
§6.9.3; it is also the oracle for the Appendix A decision table tested in CI).

**Step 1 — Operations that never fail over.** Capture, void, refund, mandate execution and mandate
revocation always stay on their connection. If one of these fails before reaching the provider,
the worker retries it on the *same* connection (same reference, same idempotency key) up to 3
times over 10 minutes.

**Step 2 — Uncertainty blocks everything.** If any attempt of the payment is `unknown` or
`request_sent`, the answer is *wait and resolve*: schedule status inquiries; the payment stays
`processing`. If the attempt is still `requires_action`, `processing` or `authorized`, the answer
is *wait*: the customer or provider is still working.

**Step 3 — Look at transport errors.**
- The request never reached the provider (DNS failure, connection refused, TLS handshake failure
  before any byte was written): this is a definitive failure with code `provider_unavailable`.
- The request *may* have reached the provider (timeout after writing, connection reset, 5xx
  without a documented "not processed" body): if the provider has **strong** idempotency and the
  error is retryable, retry the same operation with the same key (at most twice, after 1 s and
  3 s). Otherwise the attempt becomes `unknown` and is resolved by inquiry.
- The provider rate-limited the request (HTTP 429): definitive failure with code
  `provider_rate_limited` (nothing was processed).

**Step 4 — Is the failure eligible?** Only failure codes listed in the policy's
`failover.on_codes` can fail over. Declines, customer abandonment, authentication failures and
provider risk rejections are not eligible by default: another provider cannot fix the customer's
balance or change their mind.

**Step 5 — Was the customer already involved?** If a `next_action` was shown to the customer
(they saw a UPI intent, a 3DS page, a bank page):
- in a server-to-server integration with no PayMesh checkout session open, PayMesh does not fail
  over; you re-initiate the payment with the customer;
- inside an open checkout session, PayMesh fails over only if the policy sets
  `failover.after_customer_action: true`; checkout then shows the new `next_action`
  ("try another way").

**Step 6 — Budget and time.** No new attempt once `max_attempts` is reached, or when too little
time remains before `expires_at`: 120 s for UPI, 60 s for cards, 180 s for net banking, 120 s for
wallets (defaults). A 3DS re-attempt after a soft decline (below) does not count towards
`max_attempts`.

**Step 7 — Pick the alternate.** Take the next candidate from the original routing decision,
re-filtered by eligibility and health, excluding connections whose attempts failed (unless the
policy allows a same-connection retry). If none is left, no failover.

### Outcomes

| Outcome | Payment effect | Event |
|---|---|---|
| No failover | `failed` with the attempt's failure code | `payment.failed` |
| Wait | unchanged | none |
| Wait and resolve | `processing`, `outcome_uncertain: true`; status inquiry scheduled | `payment.processing` (once) |
| Retry same operation | unchanged; same attempt, same operation | none |
| Failover to another connection | new attempt; payment `processing` or `requires_customer_action` | `payment.attempt_failed`, then the new attempt's events |

### Soft declines: the 3DS re-attempt is not a failover

A card attempt soft-declined with `authentication_required` (the issuer wants 3-D Secure) is
handled **before** the procedure above (06 §6.9.5): PayMesh re-attempts once on the **same
connection** with 3DS requested, provided the connection's adapter declares the `three_ds`
capability and the payment is on-session (not a saved-card payment or a mandate execution), at
least 60 s remain before `expires_at`, no cancel is in progress and no other attempt is unknown.
If the customer had already seen a provider page for the failed attempt, the re-attempt also needs
an open checkout session, as in step 5.

- The new attempt carries `three_ds_requested: true` and `reattempt_reason:
  authentication_required`, never a `failover_reason`; it does not use the `max_attempts` budget,
  emits no `payment.attempt_failed`, and analytics do not count it as a failover. The payment
  shows the challenge as `requires_customer_action` (`payment.requires_action`).
- If the 3DS re-attempt fails, its failure runs through steps 1–7 as usual. `authentication_failed`
  or a hard decline fails the payment; an eligible failure (for example connect refused) can fail
  over to another connection, which then sees the full budget minus the real attempts.
- There is at most one 3DS re-attempt per payment. When the conditions are not met, the soft
  decline goes through steps 1–7 unchanged; `authentication_required` is not in the default
  `on_codes`, so the payment fails with it.

Details, adapter support and testing: [cards and 3-D Secure](cards-3ds.md#the-3ds-re-attempt-after-authentication_required).

### Examples

| Situation | Decision | Why |
|---|---|---|
| Provider returns a documented 503 before processing | Fail over | Definitive, `provider_unavailable`, eligible |
| TCP connect refused | Fail over | Never reached the provider |
| Request timed out after the body was written | Wait and resolve | The provider might have created the payment |
| Timeout, provider has strong idempotency | Retry same operation with the same key (max 2), then resolve | Safe by provider contract |
| UPI customer declined in app | Fail | Customer decision |
| UPI collect expired | Fail | Customer abandonment |
| UPI bank unavailable, checkout session open, `after_customer_action: true` | Fail over, show new intent | Interactive and eligible |
| Same, server-to-server | Fail with `upi_bank_unavailable` | Merchant must re-initiate with the customer |
| Card soft decline `authentication_required` | Re-attempt once on the same connection with 3DS | Not a failover (no budget, no `payment.attempt_failed`) |
| Card hard decline `insufficient_funds` | Fail | Another provider cannot fix it |
| Refund times out | Wait and resolve | Refunds never fail over |
| Earlier attempt unknown, then a webhook confirms it failed | Failover may now run | Uncertainty removed |

The payment timeline (`GET /v1/payments/{id}/timeline`, and the dashboard's payment detail) shows
each decision in plain language, for example
`Failover not allowed: attempt 1 outcome unknown (rule 06 §6.9.3 step 2)`.

## Unknown outcomes

While an attempt is unknown:

- the payment is `processing` with `outcome_uncertain: true` and is never moved to `failed` or
  `expired`;
- retrying your `POST /v1/payments` with the same `Idempotency-Key` returns the current payment
  (`processing`, `outcome_uncertain: true`) and never triggers a second provider call;
- tell the customer the payment is being confirmed, not that it failed.

Resolution schedule (status inquiries): +5 s, +15 s, +30 s, +1 m, +2 m, +5 m, +10 m, +30 m, +1 h,
then hourly until 24 h, then daily until 7 days, then a `manual_review_required` alert. A webhook
at any time resolves it, and so does reconciliation. A provider "not found" is trusted only after
the adapter's visibility delay and two consecutive not-found answers at least 30 s apart; the
attempt then fails with `not_found_at_provider`, which is failover-eligible.

`POST /v1/payments/{id}/sync` forces an immediate inquiry (rate limited to once per payment per
10 s). Operators: see the [unknown outcomes runbook](../operations/runbooks/unknown-outcomes-spike.md).
Never shorten provider deadlines during an incident; it creates more unknowns.

### Parallel attempts while unknown

`failover.allow_parallel_on_unknown` lets PayMesh start a new attempt elsewhere while an earlier
one is still unknown. It is **off by default** because it can charge a customer twice. It cannot be
enabled for automatic capture unless the tenant also enables `auto_refund_duplicates`, requires the
owner role, is audited, and the dashboard warns that customers may be charged twice and refunded.

## Late success

A provider may report success after PayMesh marked the payment `failed`, `expired` or `cancelled`.
This is common with UPI and net banking, where bank confirmation can be delayed. PayMesh accepts
these transitions only from a **verified provider observation** (signed webhook, status inquiry or
reconciliation) for an attempt of that payment:

| Transition | From | To |
|---|---|---|
| P23 | `failed` | `succeeded` |
| P24 | `expired` | `succeeded` |
| P25 | `cancelled` | `succeeded` (cancel raced with payment; also raises an alert) |
| P26 | `failed` | `authorized` (manual capture: the first card was declined on the provider's page, the next one was accepted) |

These are the only exits from a terminal state. PayMesh emits `payment.succeeded` with
`late_success: true`, or `payment.authorized` for P26.

**Your integration must handle `late_success: true`.** When you receive it:

1. The customer has paid. Do not ignore the event because you already marked the order failed.
2. Decide: **fulfil** the order (if stock and business rules allow) or **refund** the payment
   (`POST /v1/refunds` with `payment_id`).
3. Make the handler idempotent on the event ID; the same event can be delivered more than once.

```ts
case "payment.succeeded": {
  const p = event.data.object;
  if (p.late_success) {
    if (await canStillFulfil(p.order_id)) await fulfil(p.order_id);
    else await paymesh.refunds.create({ payment_id: p.id, reason: "order_cancelled" });
  } else {
    await fulfil(p.order_id);
  }
  break;
}
```

Some providers auto-refund late successes; those refunds appear with `origin: "provider_auto"`.
**[Unverified per provider]**

## Duplicate captures

If two attempts of one payment both succeed (only possible through late success of an attempt
that was failed or unknown, or with parallel-on-unknown enabled), the payment is `succeeded` with
the first confirmed attempt, the second attempt is flagged `duplicate_capture`, and PayMesh emits
`payment.duplicate_detected`. If `auto_refund_duplicates` is on (default off), PayMesh creates a
refund on the duplicate attempt (`origin: "duplicate_auto"`); otherwise you must refund it
with [`provider_payment_id`](refunds.md#duplicate-charges). The same happens when the customer pays
one provider order twice.

To avoid this, PayMesh closes the provider page of a declined attempt before it sends the customer
elsewhere: a failover, a 3DS re-attempt, or another try in the checkout session. This works with
Stripe, Cashfree and the sandbox. If the page was paid meanwhile, the payment succeeds and the next
attempt is not sent. See the
[suspected double charge runbook](../operations/runbooks/suspected-double-charge.md).

## Testing failover in the sandbox

| Amount ending | Behaviour | Expected PayMesh decision |
|---|---|---|
| `05` | Connect error before the provider accepts | Fail over |
| `06` | Timeout after the provider accepts; inquiry returns succeeded | Wait and resolve; no second attempt |
| `07` | Timeout after accept; inquiry returns failed | Wait; fail over only if the confirmed code is eligible |
| `08` | Provider 503, definitively not processed | Fail over |
| `09` | Provider 429 with `Retry-After: 2` | Treated as `provider_rate_limited` |
| `12` | Fails, then succeeds 5 minutes later | `payment.succeeded` with `late_success: true` |
| `20` | `upi_bank_unavailable` definitive | Fail (server-to-server) or fail over (checkout session with `after_customer_action`) |
| `22` | Provider duplicates the capture | `payment.duplicate_detected` |

See [sandbox.md](sandbox.md) for the full list and the scenario language.
