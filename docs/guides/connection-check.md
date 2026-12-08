# Connection check

Valid keys do not prove that a provider works. The connection check does: every step passes only
when it really happened with your account at that provider.

| Step | Passes when |
|---|---|
| `credentials` | The provider accepted the keys. |
| `payment` | A payment through this connection was captured. |
| `webhook` | A correctly signed webhook about one of its payments arrived. |
| `status_lookup` | The provider answered when PayMesh asked about one of its payments. |
| `refund` | The provider accepted a refund that PayMesh sent. |

Any traffic counts, not only test payments. New credentials or settings start the check again, and
payments started before the change no longer count. Reconciliation settings such as
`settlement_days` do not.

## Check a provider

1. Open **Providers**, choose the connection and paste its webhook URL into the provider's dashboard.
   The provider must be able to reach it, so `localhost` does not work.
2. Choose **Make a test payment**. The payment can only use this connection, whatever your routing
   policy says. In test mode the dialog shows the provider's test card or UPI ID.
3. Pay, and watch the steps pass. If the status lookup is still open, choose **Ask the provider now**.
4. Open the payment from the check and refund it.

A webhook that has not arrived 5 minutes after the first payment is shown as failed: check the URL,
the webhook secret and the chosen events at the provider.

## Before going live

A live connection added in the dashboard starts as `disabled_for_new_payments`: customers cannot use
it, but a test payment can. The test takes **real money**, so pay a small amount with your own card
and refund it; the provider may keep its fee. Then enable the connection. Until the check has
passed, the dashboard warns you. It does not stop you.

With the API:

```bash
curl https://pay.example.com/v1/admin/connections \
  -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"provider":"stripe","status":"disabled_for_new_payments","credentials":{"...":"..."}}'

curl https://pay.example.com/v1/admin/connections/conn_.../test_payment \
  -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"amount":10000,"currency":"INR"}'          # open the returned url and pay

curl https://pay.example.com/v1/admin/connections/conn_.../verification -H "Authorization: Bearer $KEY"
curl -X POST https://pay.example.com/v1/admin/connections/conn_.../enable \
  -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)"
```

`status` defaults to `active` in the API. While an old webhook secret is still accepted after a
rotation, a webhook signed with it passes the `webhook` step too, so change the secret at the
provider at the same time.
