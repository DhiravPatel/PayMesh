# Switching providers without code changes

With PayMesh, moving traffic between providers is a routing change. Your checkout and server code
talk to PayMesh, so they do not change.

## Adding a provider

1. **Connect it.** In the dashboard (Providers → Add connection) or via API:

   ```http
   POST /v1/admin/connections
   {
     "provider": "razorpay",
     "display_name": "Razorpay primary",
     "environment": "test",
     "credentials": { "key_id": "rzp_test_xxx", "key_secret": "xxx", "webhook_secret": "xxx" },
     "enabled_methods": ["upi", "card", "netbanking", "wallet"],
     "currencies": ["INR"],
     "limits": { "upi": { "max_amount": 10000000 } },
     "fees": [
       { "method": "upi", "percent_bps": 0, "fixed": 0, "currency": "INR" },
       { "method": "card", "network": "visa", "percent_bps": 200, "fixed": 0, "tax_bps": 1800 }
     ],
     "settings": { "checkout_name": "Example Shop" }
   }
   ```

   Credential fields come from the adapter manifest (`GET /v1/admin/adapters`). The response never
   contains credential values; it contains `credential_fingerprint` and the `webhook_url` to
   configure at the provider (`https://<host>/hooks/razorpay/conn_01JD...`). A credential with
   `after_webhook` (Stripe, Adyen) can be left out now and added with `rotate_credentials`.
2. **Validate** it: `POST /v1/admin/connections/{id}/validate`.
3. **Configure the provider's webhook** with the `webhook_url`.
4. **Check capabilities and maturity**: `GET /v1/admin/connections/{id}/capabilities`. In live
   mode, methods below `test_account_verified` are not routed unless the connection sets
   `allow_experimental: true`.
5. **Test** in the test environment with the provider's test mode, then repeat with live
   credentials as a separate live connection. Create it with `"status": "disabled_for_new_payments"`,
   pass its [connection check](connection-check.md), then enable it. A provider you used before
   PayMesh can be enabled at once with `skip_check` and a `skip_check_reason`.

## Moving traffic gradually

Use a `weighted` strategy and ramp it, then simulate before activating:

```json
{
  "id": "upi-migration",
  "when": { "all": [ { "field": "payment_method.type", "op": "eq", "value": "upi" } ] },
  "strategy": {
    "type": "weighted",
    "weights": { "conn_old": 90, "conn_new": 10 },
    "ramp": [
      { "at": "2026-12-08", "weights": { "conn_old": 70, "conn_new": 30 } },
      { "at": "2026-12-15", "weights": { "conn_old": 30, "conn_new": 70 } },
      { "at": "2026-12-22", "weights": { "conn_old": 0,  "conn_new": 100 } }
    ]
  }
}
```

- Weighted selection is deterministic per payment and the remaining connections stay ordered by
  weight as failover candidates.
- `POST /v1/admin/routing/simulate` shows which connection a sample payment would get.
- Activation creates an immutable version; `POST /v1/admin/routing_policies/{id}/rollback`
  returns to a previous one instantly. In-flight payments keep the version they were routed with.
- Compare the connections in Analytics (`GET /v1/admin/analytics/summary?group_by=connection,method`).
  Success rates are shown with 95% Wilson intervals and "not enough data" below 100 attempts;
  compare like-for-like method and amount mixes.

## Retiring a provider

1. Remove it from routing policies (activate a new version).
2. Disable it for new payments: `POST /v1/admin/connections/{id}/disable`. The connection becomes
   `disabled_for_new_payments`:
   - no new payments are routed to it;
   - **refunds keep working** on it, because a refund always runs on the connection that captured
     the payment; refunds never move to another provider;
   - status inquiries and inbound webhooks keep working so in-flight and unknown payments resolve
     (webhooks from a disabled connection are accepted for at least 7 days);
   - reconciliation keeps running for its settlements.
3. Keep its credentials valid at the provider for as long as you may need refunds (the provider's
   refund window) and settlement reports.
4. Fully deleting a connection requires that no payment in the refund window references it, or an
   explicit override with acknowledgement.

## What does not move automatically

| Item | Why | What to do |
|---|---|---|
| Saved cards (non-portable provider tokens) | The token exists only at the issuing provider | Customers re-save the method on the new connection; routing restricts non-portable tokens to their connection (`token_not_portable`) |
| Mandates (UPI AutoPay, card e-mandates, eNACH) | A mandate is bound to one connection and never fails over | Ask customers to approve a new mandate on the new connection; revoke the old one when done |
| Refunds of old payments | Funds were captured by the old provider | Handled automatically on the old connection (see above) |
| Disputes | Raised by the old provider | Continue on the old connection |
| Provider-specific dashboards and reports | Outside PayMesh | Keep access for finance |

## Emergency switch

If a provider fails, its circuit breaker opens and routing skips it automatically; failover
happens only for failures that are provably safe. To move traffic deliberately, either activate a
policy without that connection, or force the breaker:
`POST /v1/admin/connections/{id}/health/override` with `{"method":"upi","state":"forced_open"}`
(audited). Return it to `auto` afterwards. See the
[provider outage runbook](../operations/runbooks/provider-outage.md).
