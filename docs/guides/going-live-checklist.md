# Going-live checklist

Work through every item before switching live traffic to PayMesh. Items marked **[Legal review]**
need your counsel or your providers' confirmation; PayMesh cannot answer them for you.

## Start with the automatic check

Open **Go live** in the dashboard (or call `GET /v1/admin/go_live` with a live secret key). PayMesh checks
what it can by itself and says where to fix each item:

| Item | Must fix | Worth fixing |
| --- | --- | --- |
| Public address | `PAYMESH_PUBLIC_BASE_URL` is missing, local or plain http | |
| Production mode | `PAYMESH_ENVIRONMENT_MODE` is `development` | |
| Email | | `PAYMESH_EMAIL_TRANSPORT` is `off` or `file` |
| Sandbox | | the simulator is still on |
| Outside monitoring | | no `PAYMESH_HEARTBEAT_URL`, so nobody hears when PayMesh stops |
| Live provider connection | no live connection takes payments | |
| Connection check | the provider refuses a live connection's keys | a live connection was enabled without passing its check |
| Live routing policy | | two or more live connections and no active default policy |
| Webhooks to your server | your live endpoint's deliveries are failing | no live endpoint, or one on plain http |
| Alerts | | no live alert channel, or none that delivered its latest alert |
| Two-step verification | | `require_mfa` is off |
| Live API key | | no live secret or restricted key |

On the command line, or as a step of your deploy pipeline:

```sh
PAYMESH_SECRET_KEY=sk_live_... paymesh go-live --api-base https://pay.example.com
```

It prints the same report and exits `0` when the account is ready, `3` when something must be fixed
(with `--strict`, also when something is worth fixing) and `1` on an error. `--json` prints the
report as returned by the API. `paymesh doctor` warns about the server items too. The dashboard
Home page shows a notice while something must be fixed.

The account is ready when nothing must be fixed. Then go through the rest of this list: it covers what
only you can confirm.

## Contracts and providers

- [ ] You have a direct contract and completed onboarding/KYC with every provider you will route
      to. PayMesh never holds funds; settlements go from each provider to your bank account.
      **[Legal review]**
- [ ] Each provider's terms permit your use (some restrict third-party platforms holding
      credentials or routing). **[Legal review]**
- [ ] Live credentials are entered as **live** connections (`environment: "live"`) and
      `POST /v1/admin/connections/{id}/validate` succeeds for each.
- [ ] The `webhook_url` of every live connection is configured in that provider's dashboard, and a
      provider test event arrives (`paymesh_inbound_webhooks_total{outcome="ok"}` increases).
- [ ] Every live connection has passed its [connection check](connection-check.md): a small real
      payment, its webhook, a status lookup and the refund. PayMesh enables a live connection only then,
      unless someone skips the check; look for `skip_check_reason` in the audit log.
- [ ] Fee schedules are entered per connection if you use `lowest_cost` routing or fee analytics.
- [ ] Every method you route in live has maturity `test_account_verified` or `production` on its
      connection, or you have consciously set `allow_experimental: true` for that connection.
- [ ] UPI collect is enabled only where the provider supports it and you need it.
- [ ] Mandate and recurring limits are configured per connection from current provider and RBI
      rules, not copied from examples. **[Legal review]**

## Integration

- [ ] Your server uses a **live secret key** (`sk_live_...`) stored in a secret manager, never in
      code, logs or the browser. Use restricted keys (`rk_live_...`) with minimal scopes where
      possible, and IP allowlists for server keys.
- [ ] Browsers only ever see publishable keys (`pk_live_...`) and checkout session
      `client_secret` values.
- [ ] Every mutating call sends an `Idempotency-Key` that is stable across your own retries (the
      SDKs do this automatically). Retries after timeouts reuse the same key.
- [ ] You fulfil orders only from `payment.succeeded` webhooks or a server-side
      `GET /v1/payments/{id}`, never from the browser return to `return_url`.
- [ ] Webhook handlers verify `PayMesh-Signature` over the raw body, enforce the 300 s tolerance,
      deduplicate on the event ID, and return `2xx` quickly ([webhooks](webhooks.md)).
- [ ] You handle `payment.succeeded` with `late_success: true` (fulfil or refund) and
      `payment.duplicate_detected` ([failover behaviour](failover-behaviour.md)).
- [ ] You treat `processing` with `outcome_uncertain: true` as "being confirmed", not as failed.
- [ ] Declines are handled as payment results (`201`, `status: failed`, `failure_code`), not as
      HTTP errors.
- [ ] Your client ignores unknown fields and handles unknown enum values (new values may be added).
- [ ] You pin `PayMesh-Version` (or rely on the tenant's pinned version) and webhook endpoints have
      an explicit `api_version`.
- [ ] No card numbers are sent anywhere in requests, including `metadata`.
- [ ] Sandbox scenarios you rely on have been tested: magic amounts `05`, `06`, `07`, `08`, `10`,
      `11`, `12`, `14`, refund `06` ([sandbox](sandbox.md)).

## Routing and failover

- [ ] A live routing policy is active, validated, and simulated with representative payments for
      every enabled (method, currency) combination.
- [ ] `failover.on_codes` contains only codes you want to fail over; `after_customer_action` and
      `max_attempts` are deliberate choices.
- [ ] `allow_parallel_on_unknown` is **off** unless you have accepted double-charge-then-refund
      risk and enabled `auto_refund_duplicates`.
- [ ] `auto_refund_duplicates` and `decline_as_error` tenant settings are set deliberately.

## Webhooks and operations

- [ ] Live webhook endpoints are HTTPS, reachable, and subscribed to the events you handle.
- [ ] An [alert channel](alerts.md) exists in the live environment, its test message arrived, and
      someone reads it.
- [ ] Someone checks the [payouts](payouts.md) against your bank statement.
- [ ] Someone answers [disputes](disputes.md) before their deadline.
- [ ] Daily reconciliation runs are scheduled for each live connection and someone owns the
      discrepancy queue.

## Access control

- [ ] "Require two-step verification" (Settings → Account) is on for owners and admins, or for
      everyone, and each user keeps their recovery codes somewhere safe. Encourage passkeys (Settings →
      Security → Add a passkey): they sign in without a password, cannot be phished, and others cannot
      lock them out by typing wrong passwords.
- [ ] Every dashboard user has the least-privileged role
      (owner, admin, developer, finance, support, read_only, auditor).
- [ ] Test keys and test-only users are not used for live operations; unused keys are revoked.
- [ ] Refund permissions and thresholds match your policy.

## Self-hosted installations

- [ ] `PAYMESH_ENVIRONMENT_MODE=production`, sandbox disabled, `PAYMESH_SECRET_PEPPER` set and
      backed up (change it later only with the [pepper rotation procedure](../operations/pepper-rotation.md)).
- [ ] A database on another host uses `sslmode=verify-full` with its CA: production refuses to
      start otherwise. Turn that off (`PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false`) only for a private
      network you trust ([TLS to PostgreSQL](../operations/database-roles.md#tls-to-postgresql)).
- [ ] TLS 1.2+ terminates at Caddy/Nginx/ingress with HSTS; `PAYMESH_TRUSTED_PROXIES` lists only
      your proxies; `PAYMESH_PUBLIC_BASE_URL` is the public HTTPS URL.
- [ ] The master key (or KMS/Vault Transit) is backed up **separately** from database backups, and
      a restore drill using both has succeeded ([backup and restore](../operations/backup-restore.md)).
- [ ] PostgreSQL has WAL archiving or regular dumps, a verified restore, and monitoring.
- [ ] `paymesh doctor` passes with no warnings (configuration, `https` public URL, key file
      permissions, database, migrations, database role, database TLS, clock skew, KEK, data keys
      and audit key, secret pepper, metrics token, webhook delivery to private networks off).
- [ ] PayMesh connects as the application role, not as the owner or a superuser, and migrations
      run as the owner ([database roles](../operations/database-roles.md)). It does not check provider egress or TLS: test those
      with a live `POST /v1/admin/connections/{id}/validate` and an HTTPS request through your
      proxy.
- [ ] Uploads are scanned: `PAYMESH_CLAMAV_ADDR` points to a `clamd` daemon
      ([configuration](../reference/configuration.md)), or you accept unscanned uploads.
- [ ] Settings → Account lists your return domains, and the customer retention period matches your
      privacy policy.
- [ ] NTP is running on every host (clock skew breaks webhook signature checks).
- [ ] Prometheus scrapes `/metrics` with `PAYMESH_METRICS_TOKEN`; `/health/ready` is wired to the load balancer; runbooks are
      known to on-call ([runbooks](../operations/runbooks/README.md)).
- [ ] `PAYMESH_HEARTBEAT_URL` points to an [outside monitor](alerts.md#outside-monitoring) that pages
      someone when the pings stop, and you have seen it alert once (stop the worker for longer than the
      grace time).
- [ ] Egress from PayMesh is restricted to your providers' hosts where your platform allows it.

## Compliance

- [ ] Your PCI DSS scope is assessed with PayMesh's card model in mind (provider-hosted card
      collection; checkout.js on your payment page). **[Legal review / QSA review]**
- [ ] Data retention settings match your obligations (payments 10 years by default, PII until
      deletion request, audit events 7 years). **[Legal review]**
- [ ] Data localisation requirements for where your PayMesh database runs are met.
      **[Legal review]**
