# Quick start: first sandbox payment in under 10 minutes

This walkthrough runs PayMesh locally with Docker Compose, creates a test tenant, takes a UPI
payment through the sandbox adapter, and receives the resulting webhook on your machine. Nothing
in it needs a provider account or network access to a provider.

Requirements: Docker with Compose v2, `openssl`, `curl`, and `uuidgen` (or any UUID generator).

## 1. Start PayMesh

```bash
git clone https://github.com/DhiravPatel/PayMesh.git paymesh && cd paymesh/deploy/compose
cp .env.example .env
mkdir -p secrets && openssl rand -out secrets/master.key 32 && chmod 0400 secrets/master.key
sudo chown 65532:65532 secrets/master.key   # Linux hosts only (container runs as UID 65532)
docker compose up -d                        # postgres -> migrate (paymesh migrate up) -> paymesh :8080
```

What happens:

1. `postgres` starts and becomes healthy.
2. `migrate` runs `paymesh migrate up` once (forward-only migrations embedded in the binary,
   guarded by a PostgreSQL advisory lock) and exits.
3. `paymesh` starts in `all` mode (API + worker) on <http://localhost:8080> with
   `PAYMESH_ENVIRONMENT_MODE=development`, which enables the sandbox adapter.

`secrets/master.key` is the key-encryption key for the credential vault. Keep it out of version
control, and back it up separately from database backups: a database backup without this key
cannot decrypt stored provider credentials.

Check that it is up:

```bash
curl -fsS http://localhost:8080/health/live    # 200 while the process runs
curl -fsS http://localhost:8080/health/ready   # 200 once DB, migrations and master key are OK
```

From the repository root, `make compose-up` creates `secrets/master.key` if it is missing and runs
`docker compose up -d`.

### Without Docker

With Go 1.26, Node 20.19 or later and an empty PostgreSQL database you can run the same thing from
the repository root:

```bash
make web build                              # dashboard, checkout.js and bin/paymesh
export PAYMESH_DATABASE_URL=postgres://user:password@localhost:5432/paymesh
bin/paymesh sandbox start
```

`sandbox start` applies the migrations, creates the tenant, owner and test keys, prints them and
serves the API, worker and dashboard on <http://localhost:8080>. It keeps the master key in
`~/.paymesh`. Export the test secret key it prints (end of step 2), then continue with step 3.

## 2. Create a tenant and a test API key

```bash
docker compose exec paymesh paymesh init --tenant-name "Demo Store" --admin-email admin@example.com
```

`paymesh init` prints the tenant ID (`ten_...`), a test secret key (`sk_test_...`), a test
publishable key (`pk_test_...`), the dashboard URL (<http://localhost:8080/dashboard/>) and a
generated password for the admin e-mail address. The secret key and the password are shown once;
store them now. The dashboard asks for a new password at the first sign-in. Run `paymesh init --help` for
all options.

The server's root URL (<http://localhost:8080/>) is a public landing page that introduces PayMesh.
It shows no account data. Its Help page (<http://localhost:8080/help>) walks through this setup
step by step and offers a production setup guide as a PDF.

```bash
export PAYMESH_SECRET_KEY=sk_test_...
```

The test tenant comes with a sandbox provider connection, so payments route without any provider
credentials.

## 3. Create a payment

```bash
curl -X POST http://localhost:8080/v1/payments -H "Authorization: Bearer $PAYMESH_SECRET_KEY" \
  -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"amount":250000,"currency":"INR","order_id":"order_'$(date +%s)'","payment_method":{"type":"upi","upi":{"flow":"intent"}},"return_url":"https://merchant.example/payment-result"}'
```

`amount` is in minor units: `250000` INR is ₹2,500.00. Every mutating `POST` needs an
`Idempotency-Key`, and `order_id` must be new for every payment (the example takes it from the
clock): a second payment with the same `order_id` is refused with `409 order_id_duplicate`.
Sending the same key and body again replays the stored response with
`PayMesh-Idempotent-Replayed: true` instead of creating a second payment.

The response (`201 Created`) looks like:

```json
{
  "id": "pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4",
  "object": "payment",
  "order_id": "order_12345",
  "amount": 250000,
  "currency": "INR",
  "status": "requires_customer_action",
  "outcome_uncertain": false,
  "late_success": false,
  "payment_method": { "type": "upi", "upi": { "flow": "intent" } },
  "next_action": {
    "type": "upi_intent",
    "upi_intent": {
      "intent_url": "upi://pay?am=2500.00&cu=INR&pa=merchant%40sandbox&pn=PayMesh+Sandbox&tr=sbx_pay_...",
      "app_specific_urls": { "sandbox": "http://localhost:8080/sandbox/upi/sbx_pay_..." }
    }
  },
  "checkout_url": "http://localhost:8080/checkout/pay/pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4?token=...",
  "provider": "sandbox",
  "livemode": false,
  "simulated": true
}
```

## 4. Complete it in the sandbox

Open `checkout_url` in a browser. It is PayMesh's hosted checkout page, in test mode. There is no
real UPI app to approve in, so the page offers **Open the sandbox simulator**: click it, then click
**Approve**. The simulator plays the provider and the customer. Your browser then goes to the
payment's `return_url`; `merchant.example` does not exist, so an error page there is expected.

A few seconds later, fetch the payment:

```bash
curl -s http://localhost:8080/v1/payments/pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4 \
  -H "Authorization: Bearer $PAYMESH_SECRET_KEY"
```

`status` is now `succeeded`. The amount `250000` ends in `00`, which the sandbox treats as
"success after customer action". To skip the browser step, use an amount ending in `03`
(`250003`): that payment succeeds by itself after 30 seconds. Other endings trigger declines, timeouts after acceptance,
duplicate webhooks, late success and more; see [the sandbox guide](guides/sandbox.md).

To see why PayMesh did what it did, fetch the timeline:

```bash
curl -s http://localhost:8080/v1/payments/pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4/timeline \
  -H "Authorization: Bearer $PAYMESH_SECRET_KEY"
```

The browser redirect to `return_url` is never proof of payment. Confirm the result from your
server with the API or a webhook.

## 5. The same call from an SDK

All server SDKs generate an `Idempotency-Key` automatically for mutating calls (and reuse it for
their own network retries) unless you pass one.

The packages are not on npm, PyPI, Packagist, Maven Central or the Go module proxy yet, so install
them from your checkout of this repository. [sdks/README.md](../sdks/README.md#install) has the
commands.

### Node.js / TypeScript (`@paymesh/node`)

```ts
import PayMesh from "@paymesh/node";

const paymesh = new PayMesh(process.env.PAYMESH_SECRET_KEY!, {
  baseUrl: "http://localhost:8080",
});

const payment = await paymesh.payments.create({
  amount: 250000,
  currency: "INR",
  order_id: `order_${Date.now()}`, // your own id, new for every payment
  payment_method: { type: "upi", upi: { flow: "intent" } },
  customer: { name: "Customer", email: "customer@example.com" },
  return_url: "https://merchant.example/payment-result",
});

if (payment.status === "requires_customer_action") {
  // send payment.checkout_url (or payment.next_action) to the frontend
}
```

### Go (`github.com/paymesh/paymesh-go`)

```go
orderID := fmt.Sprintf("order_%d", time.Now().Unix()) // your own id, new for every payment
client := paymesh.NewClient(os.Getenv("PAYMESH_SECRET_KEY"),
    paymesh.WithBaseURL("http://localhost:8080"))

p, err := client.Payments.Create(ctx, &paymesh.PaymentCreateParams{
    Amount:   250000,
    Currency: "INR",
    OrderID:  orderID,
    PaymentMethod: &paymesh.PaymentMethod{
        Type: paymesh.MethodUPI,
        UPI:  &paymesh.UPIOptions{Flow: paymesh.UPIIntent},
    },
    ReturnURL: "https://merchant.example/payment-result",
}, paymesh.WithIdempotencyKey(orderID+"-attempt-1"))
if err != nil {
    var apiErr *paymesh.Error
    if errors.As(err, &apiErr) && apiErr.Code == "routing_no_eligible_provider" {
        // no connection can take this payment; see apiErr details
    }
    return err
}
fmt.Println(p.ID, p.Status)
```

### Python (`paymesh`)

```python
import os
import time
import paymesh

client = paymesh.Client(api_key=os.environ["PAYMESH_SECRET_KEY"], base_url="http://localhost:8080")

payment = client.payments.create(
    amount=250000,
    currency="INR",
    order_id=f"order_{int(time.time())}",  # your own id, new for every payment
    payment_method={"type": "upi", "upi": {"flow": "intent"}},
    return_url="https://merchant.example/payment-result",
)
print(payment.id, payment.status)
```

### PHP (`paymesh/paymesh-php`)

```php
$paymesh = new \PayMesh\Client(getenv('PAYMESH_SECRET_KEY'), ['base_url' => 'http://localhost:8080']);

$payment = $paymesh->payments->create([
    'amount' => 250000,
    'currency' => 'INR',
    'order_id' => 'order_' . time(), // your own id, new for every payment
    'payment_method' => ['type' => 'upi', 'upi' => ['flow' => 'intent']],
    'return_url' => 'https://merchant.example/payment-result',
]);
```

### Java (`io.paymesh:paymesh-java`)

```java
PayMeshClient client = PayMeshClient.builder()
    .apiKey(System.getenv("PAYMESH_SECRET_KEY"))
    .baseUrl("http://localhost:8080")
    .build();

Payment payment = client.payments().create(PaymentCreateParams.builder()
    .amount(250000L)
    .currency("INR")
    .orderId("order_" + System.currentTimeMillis()) // your own id, new for every payment
    .paymentMethod(PaymentMethod.upi(UpiFlow.INTENT))
    .returnUrl("https://merchant.example/payment-result")
    .build());
```

Every SDK call maps 1:1 to an HTTP endpoint in [api/openapi.yaml](../api/openapi.yaml).

## 6. Receive webhooks on localhost

PayMesh delivers signed events to registered webhook endpoints. For local development you do not
need a public tunnel: `paymesh listen` opens an authenticated Server-Sent Events stream
(`GET /v1/events/stream`) to your PayMesh instance and forwards each event to a local URL,
signed the same way as a real delivery.

The CLI is the `paymesh` binary. With Docker Compose, use the one in the container, which reaches
your machine as `host.docker.internal`:

```bash
docker compose exec -e PAYMESH_SECRET_KEY="$PAYMESH_SECRET_KEY" paymesh paymesh listen \
  --forward-to http://host.docker.internal:3000/webhooks/paymesh
```

On Linux your app must listen on all interfaces, not only on `127.0.0.1`, for the container to
reach it. If you built the binary yourself (`make web build`, then `bin/paymesh`):

```bash
paymesh listen --forward-to http://localhost:3000/webhooks/paymesh
```

The CLI authenticates with `PAYMESH_SECRET_KEY` and prints the signing secret (`whsec_cli_...`) it
uses for forwarded events; set it as `PAYMESH_WEBHOOK_SECRET` in your app. The secret changes with
every start unless you pass your own with `--secret`. `--api-base` selects a PayMesh at another
address. In a second terminal, export `PAYMESH_SECRET_KEY` again and cause an event; `trigger`
creates a small sandbox payment that produces it:

```bash
docker compose exec -e PAYMESH_SECRET_KEY="$PAYMESH_SECRET_KEY" paymesh paymesh trigger payment.succeeded
```

Your handler must verify the signature over the **raw** body before parsing it:

```ts
// Express
app.post("/webhooks/paymesh", express.raw({ type: "application/json" }), (req, res) => {
  let event;
  try {
    event = paymesh.webhooks.constructEvent(
      req.body,                                // raw Buffer, not parsed JSON
      req.header("PayMesh-Signature")!,
      req.header("PayMesh-Timestamp")!,
      process.env.PAYMESH_WEBHOOK_SECRET!,
    );
  } catch {
    return res.sendStatus(400);
  }
  if (alreadyProcessed(event.id)) return res.sendStatus(200);  // events are at-least-once
  if (event.type === "payment.succeeded") fulfil(event.data.object.order_id);
  res.sendStatus(200);
});
```

Provider-to-PayMesh webhooks are a separate path: with the sandbox adapter they are generated
inside PayMesh; with a real provider's test mode they need a public URL
(`/hooks/{provider_code}/{connection_id}`).

## Next steps

- [Webhooks guide](guides/webhooks.md): verification in every SDK, retries, ordering.
- [Accepting UPI](guides/accepting-upi.md) and [cards with 3DS](guides/cards-3ds.md).
- [Sandbox](guides/sandbox.md): magic amounts and scenarios for failure testing.
- [Failover behaviour](guides/failover-behaviour.md): what happens when a provider fails, and why
  you must handle `late_success`.
- [Going-live checklist](guides/going-live-checklist.md).
