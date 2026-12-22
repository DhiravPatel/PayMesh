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

1. Open **Providers**, choose the connection and follow **Set up at the provider**: the webhook URL, the
   events to choose and the provider's own steps, such as approving your domain. The provider must be
   able to reach the URL, so `localhost` does not work. Stripe and Adyen show the webhook secret only
   after you have added the URL: save it on the same page. Until then PayMesh refuses their webhooks.
2. Choose **Make a test payment**. The payment can only use this connection, whatever your routing
   policy says. In test mode the dialog shows the provider's test card or UPI ID.
3. Pay, and watch the steps pass. If the status lookup is still open, choose **Ask the provider now**.
4. Open the payment from the check and refund it. At PayU's test server refund between INR 100 and
   INR 200: smaller refunds fail there and larger ones stay in progress. At Razorpay refund less than you paid:
   a new account's balance is the payment less the fee, and a larger refund is refused.

A webhook that has not arrived 5 minutes after the first payment is shown as failed: check the URL,
the webhook secret and the chosen events at the provider.

## What each provider needs

The form explains every field. A key of the wrong environment, or with a space at its end, is refused
before anything is sent.

| Provider | Keys | Webhook secret | Also needed |
|---|---|---|---|
| Razorpay | Key ID (`rzp_test_` or `rzp_live_`), key secret | You choose it and type it at both sides | In test mode the webhook form asks for the OTP 754081 |
| Cashfree | App ID, secret key | None: the secret key signs | The customer's phone number; for live, an approved domain |
| PayU | Merchant key, merchant salt **v1** | None: the salt signs | The customer's e-mail and phone number; for live, an approved domain |
| PhonePe | Client ID, client version, client secret | A username and password you choose | One approved website per merchant ID |
| Stripe | Publishable key, secret or restricted key | `whsec_...`, shown once the endpoint exists | |
| Adyen | API key, client key (`test_` or `live_`) | HMAC key, generated on the webhook | Setting `merchant_account`; your checkout address under Allowed origins |

To try your test keys against the providers' test servers without a running PayMesh, fill in
`.env.providers` and run `sh scripts/test-providers.sh`.

## Before going live

A live connection starts as `disabled_for_new_payments`: customers cannot use it, but a test payment
can. The test takes **real money**, so pay a small amount with your own card and refund it; the
provider may keep its fee. Once every step has passed, enable the connection. Before that PayMesh
refuses (`connection_not_verified`), so nobody pays through a provider that has not proved itself.

If you know that a connection works, for example because it took payments in your old system, you can
enable it anyway: tick **Enable it anyway** and say why, or send `skip_check` with a
`skip_check_reason` of 10 to 500 characters. The reason is kept in the audit log. Test connections are
never held back, and a connection that is already active stays active when its check starts again
after new credentials.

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

`status` defaults to `active` in the API, which a live connection may only be with `skip_check`. While an old webhook secret is still accepted after a
rotation, a webhook signed with it passes the `webhook` step too, so change the secret at the
provider at the same time.
