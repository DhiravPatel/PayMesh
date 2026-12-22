# Refunds

One refund API for every provider, with over-refund protection that holds even under concurrent
requests.

To refund many payments at once, use a [batch](bulk-operations.md).

## Create a refund

```http
POST /v1/refunds
Authorization: Bearer sk_test_...
Idempotency-Key: 5b0e...
{
  "payment_id": "pay_01JD...",
  "amount": 50000,
  "reason": "requested_by_customer",
  "speed": "normal",
  "refund_reference": "rma_2231",
  "metadata": { "ticket": "CS-8812" }
}
```

`POST /v1/payments/{id}/refunds` is equivalent (the payment ID comes from the path).

| Field | Required | Notes |
|---|---|---|
| `payment_id` | yes | |
| `amount` | no | Default: remaining refundable amount |
| `reason` | no | `requested_by_customer`, `duplicate`, `fraudulent`, `order_cancelled`, `other` |
| `speed` | no | `normal` or `instant` (only if the connection declares `refund.instant`; providers may charge) **[Unverified per provider]** |
| `refund_reference` | no | Your reference, unique per tenant |
| `provider_payment_id` | no | Refund a duplicate charge instead of the payment, see [below](#duplicate-charges) |
| `reverse_transfers` | no | Take the payment's [transfers](transfers.md#refunds) back in proportion once the refund succeeded; also needs `payments:write` |
| `metadata` | no | |

Response `201`:

```json
{
  "id": "rfd_01JD...",
  "object": "refund",
  "payment_id": "pay_01JD...",
  "amount": 50000,
  "currency": "INR",
  "status": "processing",
  "origin": "merchant",
  "provider": "cashfree",
  "provider_refund_id": "cf_rfd_...",
  "speed_requested": "normal",
  "speed_processed": "normal",
  "created_at": "2026-11-29T07:10:00.000Z"
}
```

`arn` (cards) or `utr`/`rrn` (UPI/IMPS) appear when the provider exposes them; give them to
customers asking where their money is. `speed_processed` can differ from `speed_requested`.

## Rules

- **Same connection, always.** A refund runs on the connection and provider payment that captured
  the funds. Refunds never fail over to another provider. Disabled connections
  (`disabled_for_new_payments`) keep processing refunds and status inquiries.
- **Refundable amount** = `amount_captured − amount_refunded − amount_refund_pending`, checked and
  reserved in one database transaction with a row lock. Invariant:
  `amount_refunded + amount_refund_pending ≤ amount_captured`.
- Partial refunds need `RefundCaps.Partial`; several partial refunds need `RefundCaps.Multiple`.
  Otherwise [`capability_not_supported`](../reference/errors/capability_not_supported.md).
- Currency always equals the payment currency.
- Only `succeeded` payments are refundable. A refund on a disputed payment is allowed only if the
  provider permits it.
- In the dashboard, refunds require a role with refund permission; large refunds require recent
  re-authentication (and a second approver in Enterprise). In live mode the re-authentication
  threshold (`refund_approval_threshold`) applies to the user's refunds of the last 24 hours plus
  the new one, so several small refunds cannot add up past it without re-authenticating.
- The support role may refund only up to a per-user limit per 24 hours, and cannot refund at all
  until an owner or admin sets one: **Settings → Users & roles → Refund limit per 24 hours**, or
  `PATCH /v1/admin/users/{id}` with `{"refund_limit": <minor units>}`. Changing the limit requires
  recent re-authentication and is audited as `user.refund_limit_changed`.
- An API key may carry a `daily_refund_limit` (minor units), set when the key is created
  (`POST /v1/admin/api_keys`, or the dashboard's **Developers → API keys** form) and changed with
  `PATCH /v1/admin/api_keys/{id}` (`{"daily_refund_limit": 50000}`, or `null` to remove it) or the
  key's **Edit** button. Useful for restricted keys with `refunds:write`. A new limit applies to the
  next refund; refunds the key made in the last 24 hours count towards it. Raising or removing a limit is
  allowed to whoever could create such a key: a developer can lower a secret key's limit but not lift
  it. Changes are audited as `api_key.updated`.
- Rolling a key keeps its limit and its budget: the refunds of the old key count towards the new
  key's limit, and both share it while the old key still works. A change of the new key's limit
  applies to the old key too. Only the newest key of a roll can be changed.
- Both limits are rolling 24-hour caps per user or per key, in the payment's environment and
  currency: a refund is refused with
  [`permission_denied`](../reference/errors/permission_denied.md) when it would take the total of
  that user's or key's refunds created in the last 24 hours above the limit. Pending, processing,
  unknown and succeeded refunds count; failed and cancelled ones do not. Splitting a refund into
  smaller ones does not get around the limit. The limit is a plain number of minor units,
  whatever the payment's currency.

## Lifecycle

| Status | Meaning |
|---|---|
| `pending` | Created and reserved, not yet sent |
| `processing` | Provider accepted it, not complete |
| `succeeded` | Provider confirmed it |
| `failed` | Provider rejected it; the reservation is released |
| `unknown` | Outcome uncertain (for example a timeout after sending); the reservation is kept |
| `cancelled` | Cancelled before sending (`POST /v1/refunds/{id}/cancel`, scheduled refunds only) |

A `succeeded` refund can later be reversed by the provider (for example a refund to a closed
account): the refund moves to `failed`, `refund.reversed` is emitted, and `amount_refunded`
decreases.

Unknown refunds are never blindly resent (unless the provider's refund idempotency is `strong`).
PayMesh resolves them by status inquiry on the same schedule as payments (+5 s, +15 s, +30 s, +1 m,
... up to 7 days). `POST /v1/refunds/{id}/sync` forces an inquiry.

The payment's `refund_status` is `none`, `partial` or `full`. A refunded payment stays `succeeded`:
refunds are separate objects.

## Events

`refund.created`, `refund.processing`, `refund.succeeded`, `refund.failed`, `refund.reversed`.

## Errors

| Code | HTTP | Fix |
|---|---|---|
| [`refund_amount_exceeds_refundable`](../reference/errors/refund_amount_exceeds_refundable.md) | 422 | Lower the amount; check pending refunds |
| [`payment_not_refundable`](../reference/errors/payment_not_refundable.md) | 409 | Payment not succeeded, or disputed and the provider forbids refunds |
| [`refund_window_expired`](../reference/errors/refund_window_expired.md) | 422 | Provider window passed (for example 180 days; per adapter configuration **[Unverified per provider]**); pay the customer back off-platform |
| [`capability_not_supported`](../reference/errors/capability_not_supported.md) | 422 | Partial or multiple partial refunds not supported by the provider |

## Duplicate charges

When a customer was charged twice, you get `payment.duplicate_detected`. The duplicate is either a
second attempt (`duplicate_capture: true`) or a second payment of the same provider order
(`duplicate_provider_payment_ids` on the attempt). To return it, send its provider payment ID:

```json
{ "payment_id": "pay_...", "provider_payment_id": "pay_LateOne", "reason": "duplicate" }
```

This does not change the payment's `amount_refunded`, and the payment itself stays refundable. For a
second payment of the same order the connection must declare `refund.by_payment` (Razorpay and the
sandbox); otherwise the answer is `capability_not_supported` and you refund it in the provider's
dashboard.

## Automatic refunds

- [Duplicate charges](#duplicate-charges) are refunded automatically only if the tenant
  setting `auto_refund_duplicates` is on (default off); such refunds have
  `origin: "duplicate_auto"`.
- Provider auto-refunds (for example of late UPI successes, where offered) are ingested with
  `origin: "provider_auto"`. **[Unverified per provider]**

## Listing

`GET /v1/refunds?payment_id=pay_...&status=processing`, `GET /v1/refunds/{id}`.

## Testing

Sandbox refund amounts: ending `01` fails, `06` times out after acceptance (unknown, then
succeeded), `12` succeeds and is later reversed. See [sandbox.md](sandbox.md).
