# Webhooks

PayMesh sends one signed event format for every provider. This guide covers registering an
endpoint, verifying signatures (in every SDK and without one), retries, ordering and recovery.

Two different webhook paths exist:

| Path | Direction | Who verifies |
|---|---|---|
| `POST /hooks/{provider_code}/{connection_id}` | Provider → PayMesh | PayMesh (per-connection provider secret, before parsing anything) |
| Your endpoint URL | PayMesh → you | You (PayMesh endpoint secret `whsec_...`) |

This guide is about the second one. For the first, copy the `webhook_url` shown on each
provider connection into the provider's dashboard.

## Register an endpoint

```http
POST /v1/admin/webhook_endpoints
Authorization: Bearer sk_test_...
Idempotency-Key: ...
{
  "url": "https://merchant.example/webhooks/paymesh",
  "events": ["payment.*", "refund.succeeded", "refund.failed"],
  "api_version": "2026-12-01",
  "description": "Order service"
}
```

The response contains `secret` (`whsec_...`) **once**. Store it like a password.

- URLs must be HTTPS in live mode. PayMesh resolves the hostname and rejects private, loopback,
  link-local, CGNAT, multicast and cloud-metadata addresses (IPv4 and IPv6, including IPv4-mapped
  IPv6), pins the resolved IP to defeat DNS rebinding, and never follows redirects
  ([`webhook_endpoint_invalid`](../reference/errors/webhook_endpoint_invalid.md)). Self-hosted
  operators can allow private ranges with `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true`.
- The hostname must exist when you register it, so `merchant.example` above is refused: use your
  own. For an app on your own machine, `paymesh listen` needs no endpoint
  ([local development](#local-development)).
- `events` accepts wildcards such as `payment.*`. A restricted key may only subscribe to events of resources
  it can read: `payment.*` needs `payments:read`, `subscription.*` needs `mandates:read`, and `*` needs every
  read scope (403 `permission_denied` otherwise). Listing, reading and redelivering events follows the same rule.
- Events are rendered in the endpoint's `api_version`.

Other operations: `GET|PATCH|DELETE /v1/admin/webhook_endpoints/{id}`,
`POST .../{id}/pause|resume`, `POST .../{id}/test` with `{"event_type":"payment.succeeded"}`,
`GET .../{id}/deliveries`, `POST /v1/admin/events/{id}/redeliver` with `{"endpoint_id":"whe_..."}`.
`resume` also re-enables an endpoint PayMesh disabled automatically (see the delivery table below);
events dead-lettered while it was disabled are not resent until you redeliver them.

## What a delivery looks like

```http
POST /webhooks/paymesh HTTP/1.1
Content-Type: application/json
User-Agent: PayMesh-Webhooks/2.0
PayMesh-Event-Id: evt_01JDA7...
PayMesh-Timestamp: 1764399600
PayMesh-Signature: v1=5257a869e7ecebeda32affa62cdca3fa51cad7e77a0e56ff536d0ce8e108d8bd

{
  "id": "evt_01JDA7...",
  "object": "event",
  "type": "payment.succeeded",
  "api_version": "2026-12-01",
  "created_at": "2026-11-29T07:00:00.000Z",
  "livemode": false,
  "tenant_id": "ten_01JD...",
  "data": {
    "object": {
      "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
      "object": "payment",
      "order_id": "order_12345",
      "amount": 250000,
      "currency": "INR",
      "status": "succeeded",
      "late_success": false,
      "payment_method": { "type": "upi", "upi": { "flow": "intent", "payer_vpa_masked": "cu****@okbank" } },
      "amount_captured": 250000,
      "amount_refunded": 0,
      "created_at": "2026-11-29T06:59:41.000Z",
      "updated_at": "2026-11-29T07:00:00.000Z"
    },
    "previous_attributes": { "status": "requires_customer_action" }
  },
  "sequence": 4
}
```

## Signature scheme

```
PayMesh-Signature: v1=<hex HMAC-SHA256(endpoint_secret, timestamp + "." + raw_body)>
```

- `timestamp` is the exact `PayMesh-Timestamp` header string (Unix seconds).
- `raw_body` is the request body **bytes as received**. Re-serialising parsed JSON changes the
  bytes and breaks verification.
- During secret rotation the header carries several values separated by `, `
  (`v1=<new>, v1=<old>`). Accept the event if **any** `v1` value matches.

Verification steps:

1. Collect every `v1=` value from `PayMesh-Signature`.
2. Reject if `|now − PayMesh-Timestamp| > 300` seconds (replay protection).
3. Compute the expected HMAC and compare it to each value in **constant time**.
4. Deduplicate on the event ID (`PayMesh-Event-Id`, equal to the body's `id`).

Respond with any `2xx` quickly (within the 10 s timeout); do slow work asynchronously. Return
`400` when verification fails.

## Verification with the SDKs

Every server SDK exposes the same helper: `constructEvent(rawBody, signatureHeader,
timestampHeader, secret)` with a default tolerance of 300 s. It throws/returns an error on any
failure (missing `v1`, stale timestamp, no matching signature, invalid JSON).

### Node.js (Express)

```ts
import express from "express";
import PayMesh from "@paymesh/node";

const paymesh = new PayMesh(process.env.PAYMESH_SECRET_KEY!);
const app = express();

app.post("/webhooks/paymesh", express.raw({ type: "application/json" }), async (req, res) => {
  let event;
  try {
    event = paymesh.webhooks.constructEvent(
      req.body,                                  // Buffer: raw body, not parsed JSON
      req.header("PayMesh-Signature")!,
      req.header("PayMesh-Timestamp")!,
      process.env.PAYMESH_WEBHOOK_SECRET!,
    );
  } catch {
    return res.sendStatus(400);
  }
  if (await alreadyProcessed(event.id)) return res.sendStatus(200);
  await enqueue(event);                          // process asynchronously
  res.sendStatus(200);
});
```

### Go

```go
import "github.com/paymesh/paymesh-go/webhook"

func handler(w http.ResponseWriter, r *http.Request) {
    body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
    if err != nil {
        w.WriteHeader(http.StatusBadRequest)
        return
    }
    ev, err := webhook.ConstructEvent(body,
        r.Header.Get("PayMesh-Signature"), r.Header.Get("PayMesh-Timestamp"),
        os.Getenv("PAYMESH_WEBHOOK_SECRET"))
    if err != nil {
        w.WriteHeader(http.StatusBadRequest)
        return
    }
    if alreadyProcessed(ev.ID) {
        w.WriteHeader(http.StatusOK)
        return
    }
    enqueue(ev)
    w.WriteHeader(http.StatusOK)
}
```

### Python (Flask)

```python
import os
import paymesh
from flask import Flask, request

app = Flask(__name__)

@app.post("/webhooks/paymesh")
def paymesh_webhook():
    try:
        event = paymesh.Webhook.construct_event(
            request.get_data(),                      # raw bytes
            request.headers["PayMesh-Signature"],
            request.headers["PayMesh-Timestamp"],
            os.environ["PAYMESH_WEBHOOK_SECRET"],
        )
    except (KeyError, paymesh.SignatureVerificationError):
        return "", 400
    if already_processed(event.id):
        return "", 200
    enqueue(event)
    return "", 200
```

### PHP

```php
<?php
$payload = file_get_contents('php://input');
try {
    $event = \PayMesh\Webhook::constructEvent(
        $payload,
        $_SERVER['HTTP_PAYMESH_SIGNATURE'] ?? '',
        $_SERVER['HTTP_PAYMESH_TIMESTAMP'] ?? '',
        getenv('PAYMESH_WEBHOOK_SECRET')
    );
} catch (\PayMesh\Exception\SignatureVerificationException $e) {
    http_response_code(400);
    exit;
}
if (alreadyProcessed($event->id)) { http_response_code(200); exit; }
enqueue($event);
http_response_code(200);
```

### Java

```java
// e.g. inside a Spring @PostMapping handler receiving the raw body as byte[]
public ResponseEntity<Void> handle(@RequestBody byte[] rawBody,
                                   @RequestHeader("PayMesh-Signature") String signature,
                                   @RequestHeader("PayMesh-Timestamp") String timestamp) {
    Event event;
    try {
        event = Webhook.constructEvent(rawBody, signature, timestamp,
                System.getenv("PAYMESH_WEBHOOK_SECRET"));
    } catch (SignatureVerificationException e) {
        return ResponseEntity.badRequest().build();
    }
    if (alreadyProcessed(event.getId())) return ResponseEntity.ok().build();
    enqueue(event);
    return ResponseEntity.ok().build();
}
```

## Verification without an SDK

These reference implementations follow the exact algorithm above. Use them as a model for any
other language.

### Node.js (no dependencies)

```js
import crypto from "node:crypto";

export function verifyPayMeshWebhook(rawBody, signatureHeader, timestampHeader, secret, toleranceSec = 300) {
  if (!/^\d+$/.test(timestampHeader ?? "")) throw new Error("invalid timestamp");
  const ts = Number(timestampHeader);
  if (Math.abs(Math.floor(Date.now() / 1000) - ts) > toleranceSec) throw new Error("timestamp outside tolerance");

  const candidates = (signatureHeader ?? "")
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part.startsWith("v1="))
    .map((part) => part.slice(3))
    .filter((sig) => sig.length > 0);
  if (candidates.length === 0) throw new Error("no v1 signature");

  const expected = crypto
    .createHmac("sha256", secret)
    .update(`${timestampHeader}.`)
    .update(rawBody)                       // Buffer with the raw request body
    .digest();

  const match = candidates.some((sig) => {
    const given = Buffer.from(sig, "hex");
    return given.length === expected.length && crypto.timingSafeEqual(given, expected);
  });
  if (!match) throw new Error("signature mismatch");
  return JSON.parse(rawBody.toString("utf8"));
}
```

### Python (standard library)

```python
import hashlib
import hmac
import json
import time


class SignatureVerificationError(Exception):
    pass


def verify_paymesh_webhook(raw_body: bytes, signature_header: str, timestamp_header: str,
                           secret: str, tolerance: int = 300) -> dict:
    if not timestamp_header or not timestamp_header.isdigit():
        raise SignatureVerificationError("invalid timestamp")
    if abs(int(time.time()) - int(timestamp_header)) > tolerance:
        raise SignatureVerificationError("timestamp outside tolerance")

    candidates = [part.strip()[3:] for part in (signature_header or "").split(",")
                  if part.strip().startswith("v1=") and len(part.strip()) > 3]
    if not candidates:
        raise SignatureVerificationError("no v1 signature")

    expected = hmac.new(secret.encode("utf-8"),
                        timestamp_header.encode("ascii") + b"." + raw_body,
                        hashlib.sha256).hexdigest()
    if not any(hmac.compare_digest(expected, sig) for sig in candidates):
        raise SignatureVerificationError("signature mismatch")
    try:
        return json.loads(raw_body)
    except ValueError as exc:
        raise SignatureVerificationError("invalid JSON") from exc
```

### Go (standard library)

```go
func VerifyPayMeshWebhook(body []byte, sigHeader, tsHeader, secret string, tolerance time.Duration) error {
    ts, err := strconv.ParseInt(tsHeader, 10, 64)
    if err != nil {
        return errors.New("invalid timestamp")
    }
    if d := time.Since(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
        return errors.New("timestamp outside tolerance")
    }
    mac := hmac.New(sha256.New, []byte(secret))
    mac.Write([]byte(tsHeader + "."))
    mac.Write(body)
    expected := mac.Sum(nil)
    for _, part := range strings.Split(sigHeader, ",") {
        part = strings.TrimSpace(part)
        if !strings.HasPrefix(part, "v1=") {
            continue
        }
        given, err := hex.DecodeString(strings.TrimPrefix(part, "v1="))
        if err == nil && hmac.Equal(given, expected) {
            return nil
        }
    }
    return errors.New("signature mismatch")
}
```

## Delivery and retries

| Parameter | Default |
|---|---|
| Timeout | 10 s total, 3 s connect |
| Success | Any `2xx`. Redirects are not followed. |
| Retry schedule | Immediately, 1 m, 5 m, 30 m, 2 h, 5 h, 10 h, 10 h, 10 h (9 attempts, about 38 h), each ±20% jitter |
| After the final failure | Delivery `dead` → dead-letter queue; endpoint health degraded |
| Auto-disable | After 3 consecutive days without a successful delivery: status `disabled` with a `disabled_reason`, outstanding deliveries dead-lettered, and a warning on the dashboard home. Re-enable with `resume` (dashboard: **Re-enable**), then redeliver from the dead-letter queue |
| Concurrency | Max 10 in-flight per endpoint (SaaS default; configurable self-hosted) |
| Stored response | Status code and the first 1 KiB of the response body (redacted) |
| Manual redelivery | Dashboard or `POST /v1/admin/events/{id}/redeliver`; audited; same event ID |

Self-hosted operators can change the attempt count with `PAYMESH_WEBHOOK_MAX_ATTEMPTS`.
Delivery history per endpoint: `GET /v1/admin/webhook_endpoints/{id}/deliveries` (status
`pending|succeeded|failed|dead`, `attempt_count`, `last_status_code`, `last_error`,
`next_attempt_at`).

## Duplicates and ordering

- Delivery is **at-least-once**. The same event (same `id`) can arrive more than once: after a
  timeout, a worker restart, or a manual redelivery. Store processed event IDs and skip repeats.
- Events are **not strictly ordered** across objects, and ordering per object is best effort.
  Each event has `sequence`, which increases per object. Keep the last processed `sequence` per
  object ID and ignore events with a lower one, or re-fetch the object
  (`GET /v1/payments/{id}`) and act on its current state.
- Use `data.previous_attributes` to see what changed.

## Events you must handle

- `payment.succeeded` with `data.object.late_success: true`: the payment had already been
  reported `failed`, `expired` or `cancelled`, and the provider later confirmed success. Fulfil
  the order or refund it. See [failover behaviour](failover-behaviour.md#late-success).
- `payment.duplicate_detected`: two attempts of one payment succeeded; one needs a refund unless
  `auto_refund_duplicates` is on.
- `payment.processing` with `outcome_uncertain: true`: do not tell the customer the payment
  failed; PayMesh is resolving it.

## Event catalogue

| Event | When | `data.object` |
|---|---|---|
| `payment.created` | Payment created | payment |
| `payment.requires_review` | Risk review required | payment |
| `payment.requires_action` | Customer action needed (`next_action` set) | payment |
| `payment.processing` | Provider processing, or outcome uncertain | payment |
| `payment.authorized` | Manual-capture authorization held | payment |
| `payment.succeeded` | Captured (including `late_success: true`) | payment |
| `payment.failed` | Final failure | payment |
| `payment.attempt_failed` | One attempt failed and PayMesh failed over | payment (+ `data.attempt`) |
| `payment.cancelled` | Cancelled or voided | payment |
| `payment.expired` | Expired | payment |
| `payment.capture_failed` | A capture failed, or the provider took one back (`capture_failed: true` on the payment) | payment (+ `data.failure_code`, `data.failure_message`) |
| `payment.duplicate_detected` | The customer was charged twice | payment (+ attempts, and `data.duplicate_provider_payment_ids` when one provider order was paid twice) |
| `refund.created` | Refund created | refund |
| `refund.processing` | Accepted by provider | refund |
| `refund.succeeded` | Confirmed | refund |
| `refund.failed` | Rejected | refund |
| `refund.reversed` | Succeeded refund later reversed by provider | refund |
| `mandate.requires_action`, `mandate.active`, `mandate.paused`, `mandate.revoked`, `mandate.expired`, `mandate.failed` | Mandate lifecycle | mandate |
| `subscription.created`, `subscription.active`, `subscription.past_due`, `subscription.unpaid`, `subscription.paused`, `subscription.cancelled`, `subscription.completed` | [Subscription](subscriptions.md) created, or its status changed | subscription |
| `subscription.updated` | Its plan, number of periods, metadata or planned cancellation changed | subscription |
| `subscription_charge.paid` | A period was paid: give access until `period_end`. `amount` 0: a credit paid it, without a debit | subscription_charge |
| `subscription_charge.failed` | A debit failed. `next_attempt_at` is set if it is tried again, `pay_url` if the customer can pay it themselves | subscription_charge |
| `subscription_charge.duplicate_payment` | A period was paid twice: refund `duplicate_payment_id` | subscription_charge |
| `invoice.issued`, `credit_note.issued` | An [invoice](invoices.md) or credit note was issued. The buyer is masked | invoice |
| `dispute.created`, `dispute.updated`, `dispute.closed` | Dispute lifecycle | dispute |
| `dispute.evidence_due_soon` | Evidence is due in 7, 3 or 1 days (`data.days_remaining`) and none was submitted | dispute |
| `checkout_session.completed`, `checkout_session.expired` | Session lifecycle | checkout_session |
| `payment_link.paid`, `payment_link.completed`, `payment_link.expired` | [Payment link](payment-links.md#events) received a payment, takes no more, or expired; `paid` carries `data.payment` | payment_link |
| `payment_page_order.paid` | An order of a [payment page](payment-pages.md#orders) was paid. Without the customer and their answers | payment_page_order |
| `batch.completed` | Every row of a [batch](bulk-operations.md) was tried | batch |
| `transfer.processed`, `transfer.failed`, `transfer.reversed` | A [transfer](transfers.md) reached its recipient, failed, or had money taken back | transfer |
| `transfer_plan.failed` | The [split plan](transfers.md#split-automatically-split-plans) of a captured payment could not be carried out | transfer_plan |
| `refund_transfer_reversal.failed` | A [refund that takes transfers back](transfers.md#refunds) could not take every share back | refund_transfer_reversal |
| `virtual_account.created`, `virtual_account.closed` | A [virtual account](virtual-accounts.md) was opened at the provider, or closed (by you, at its expiry, or by the provider unused) | virtual_account |
| `qr_code.created`, `qr_code.closed` | A [UPI QR code](qr-codes.md) was made at the provider, or closed (paid, closed by you, or expired) | qr_code |
| `payment_method.attached`, `payment_method.detached` | A [saved method](saved-methods.md) was saved for a customer, or removed (by you, by the customer in the [portal](customer-portal.md), or with the customer's erasure) | payment_method |
| `customer.updated` | A customer's details changed through the API, the dashboard or the [customer portal](customer-portal.md#the-customer-updates-their-details). The object is masked, as without `customer_pii`; `data.changed_fields` lists the fields (`name`, `email`, `phone`, `tax_id`, `address`, `metadata`, `reference`) and `data.via` is `api` or `customer_portal` | customer |
| `connection.health_changed` | Breaker opened/closed/degraded | connection (no secrets) |
| `connection.credentials_invalid` | Provider rejected credentials | connection |
| `reconciliation.completed` | Run finished | reconciliation_run |
| `reconciliation.discrepancy_detected` | Item needs review | reconciliation_item |
| `settlement.reported` | A [payout](payouts.md) was read for the first time, or its status changed (`state`) | settlement |

JSON Schemas for each event type are published under
[`api/events/2026-12-01/`](../../api/events/2026-12-01/).

## Recovering missed events

`GET /v1/events?type=payment.succeeded&created[gte]=2026-11-29T00:00:00Z` returns the same event
objects that were sent to webhooks (retained 30 days by default). Use it after an outage of your
endpoint, then process them with the same dedupe logic.

## Rotating the endpoint secret

```http
POST /v1/admin/webhook_endpoints/whe_01JD.../rotate_secret
{ "overlap_hours": 24 }
```

The new secret signs immediately; the old one also signs (a second `v1=` value) for the overlap
window (default 24 h, max 7 days). Deploy the new secret within the window. Because the SDK
helpers accept any matching `v1`, you can also verify against both secrets during the switch.

## Local development

`paymesh listen --forward-to http://localhost:3000/webhooks/paymesh` streams events from
`GET /v1/events/stream` (Server-Sent Events) and forwards them, signed, to your local server; no
public tunnel is needed. `paymesh trigger payment.succeeded` emits a test event. See the
[quick start](../quickstart.md#6-receive-webhooks-on-localhost).
