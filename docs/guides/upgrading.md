# Upgrading PayMesh

## Compatibility rules

- Migrations are **forward-only** and embedded in the binary. Any breaking schema change is split
  into **expand → migrate → contract** across at least two releases, so old and new replicas can
  run side by side during a rolling upgrade.
- Every release states its **minimum upgrade-from version**. Skipping more than two minor versions
  requires stepping through intermediate releases.
- `paymesh migrate up` takes a PostgreSQL advisory lock; concurrent runs (for example two pods
  starting at once) wait instead of racing.
- Within API v1, behaviour changes are introduced only with a new dated `PayMesh-Version`; older
  versions are supported for at least 24 months after a deprecation notice. Upgrading the server
  does not change the API version your tenant or webhook endpoints are pinned to.
- `paymesh migrate down-to <version>` exists but always refuses: there are no down migrations.
  Rollback means restore plus the previous binary.

## Before you upgrade

1. Read the release notes: minimum upgrade-from version, migrations included, and whether any
   migration is not backward compatible (in which case the notes document the rollback).
2. Verify the release artifacts (cosign signature, checksums, SBOM).
3. Take a backup and confirm it: `paymesh backup create`, then `paymesh backup verify`. Make sure
   the master key backup is current and stored separately.
4. Run `paymesh doctor` with the current version and fix anything it reports.
5. Check that there is no large outbox or job backlog (`paymesh_outbox_lag_seconds`,
   `paymesh_jobs_pending`), and avoid upgrading during a provider incident.

## Migrations that build indexes

A migration that builds an index blocks writes to that table until it finishes: well under a second
on small tables, possibly minutes with tens of millions of payments. Migration 0021 builds indexes
on `webhook_deliveries`, `payment_attempts` and `routing_decisions` (about 15 seconds with a million
payments), migration 0026 on `payment_attempts`, migration 0029 on `checkout_sessions`, migration 0033 on `audit_events`, migration 0018 on `payments`, `customers`, `checkout_sessions`, `payment_method_tokens`
and `reconciliation_items`. On a large installation, either upgrade in a quiet period or build them
beforehand, as the table owner, with `psql` (not inside a transaction). Payments continue meanwhile:

```sql
SET lock_timeout = '3s';  -- repeat a statement that times out
ALTER TABLE payments ADD COLUMN IF NOT EXISTS guest_erased_at timestamptz;
CREATE INDEX CONCURRENTLY customers_retention ON customers (tenant_id, environment, updated_at, id) WHERE anonymised_at IS NULL;
CREATE INDEX CONCURRENTLY checkout_sessions_customer ON checkout_sessions (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX CONCURRENTLY payment_method_tokens_customer ON payment_method_tokens (tenant_id, environment, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX CONCURRENTLY reconciliation_items_open_object ON reconciliation_items (tenant_id, environment, paymesh_object_id)
  WHERE status = 'open' AND paymesh_object_id IS NOT NULL;

-- Migration 0021.
CREATE INDEX CONCURRENTLY webhook_deliveries_endpoint_due ON webhook_deliveries (endpoint_id, next_attempt_at, id)
  WHERE status IN ('pending', 'failed');
CREATE INDEX CONCURRENTLY webhook_deliveries_open ON webhook_deliveries (tenant_id, environment, status) WHERE status <> 'succeeded';
CREATE INDEX CONCURRENTLY payment_attempts_utr ON payment_attempts (tenant_id, utr) WHERE utr IS NOT NULL;
CREATE INDEX CONCURRENTLY payment_attempts_rrn ON payment_attempts (tenant_id, rrn) WHERE rrn IS NOT NULL;
CREATE INDEX CONCURRENTLY payment_attempts_arn ON payment_attempts (tenant_id, arn) WHERE arn IS NOT NULL;
CREATE INDEX CONCURRENTLY routing_decisions_list ON routing_decisions (tenant_id, environment, created_at DESC, id DESC);

-- Migration 0026.
CREATE INDEX CONCURRENTLY payment_attempts_captured ON payment_attempts (connection_id, completed_at) WHERE status = 'succeeded';

-- Migration 0029.
ALTER TABLE checkout_sessions ADD COLUMN IF NOT EXISTS subscription_charge_id text;
CREATE INDEX CONCURRENTLY checkout_sessions_subscription_charge ON checkout_sessions (subscription_charge_id) WHERE subscription_charge_id IS NOT NULL;

-- Migration 0033
CREATE INDEX CONCURRENTLY audit_events_tenant_seq ON audit_events (tenant_id, seq DESC);

-- Migration 0018 again: payments is partitioned, so build each partition's index first.
SELECT format('CREATE INDEX CONCURRENTLY %I ON %s (tenant_id, environment, token_id) WHERE token_id IS NOT NULL',
  inhrelid::regclass || '_token', inhrelid::regclass) FROM pg_inherits WHERE inhparent = 'payments'::regclass \gexec
SELECT format('CREATE INDEX CONCURRENTLY %I ON %s (tenant_id, environment, created_at, id) WHERE customer_id IS NULL AND guest_erased_at IS NULL',
  inhrelid::regclass || '_guest', inhrelid::regclass) FROM pg_inherits WHERE inhparent = 'payments'::regclass \gexec
```

The migrations then skip these and adopt the partition indexes, which takes moments. If a
`CONCURRENTLY` build fails, drop the invalid index it leaves before you repeat it.

## Upgrade procedure

### Docker Compose

```bash
cd deploy/compose
# in .env, set PAYMESH_IMAGE=ghcr.io/paymesh/paymesh:<version>
docker compose pull
docker compose up -d     # the migrate service runs `paymesh migrate up` before paymesh starts
docker compose exec paymesh paymesh doctor
```

### Kubernetes (Helm)

```bash
helm upgrade paymesh deploy/helm/paymesh -f my-values.yaml --set image.tag=<version>
```

The migration Job runs as a `pre-upgrade` hook; Deployments roll only after it succeeds. API and
worker pods drain for up to 30 s (`terminationGracePeriodSeconds`) so in-flight requests finish.

### systemd

```bash
sudo install -m 0755 paymesh /usr/local/bin/paymesh.new && sudo mv /usr/local/bin/paymesh.new /usr/local/bin/paymesh
sudo systemctl start paymesh-migrate      # one-shot unit: `paymesh migrate up` with the units' environment
sudo systemctl restart paymesh-api paymesh-worker
sudo -u paymesh sh -c 'set -a; . /etc/paymesh/paymesh.env; exec paymesh doctor'
```

For multi-node installs: run migrations once, then restart api replicas one at a time behind the
load balancer, then workers.

## Provider connections after migration 0022

The release with migration 0022 changes the provider adapters. Check each provider you use:

- **PhonePe** needs new credentials before it takes payments again: client ID, client version,
  client secret, webhook username and webhook password. PhonePe no longer supports its old API
  (v1). Payments made through it cannot be refunded or looked up in PayMesh: use PhonePe's
  dashboard.
- **Stripe** uses API version 2026-07-29.dahlia. Set your webhook endpoint to version 2025-03-31 or
  newer. A restricted key needs write access to Customers and PaymentMethods to save cards. BHD,
  JOD, KWD, OMR, TND, BGN and STN are no longer offered.
- **Adyen:** subscribe to all dispute events and `OFFER_CLOSED`. Turn on "Include the
  originalReference for CHARGEBACK_REVERSED events". References in Adyen's reports now end in
  `-manual` or `-direct`. ANG, BGN and LBP are no longer offered.
- **Razorpay:** subscribe to the events listed in the adapter's README (disputes are new), and set `checkout_name`.
  Pages of your own that open Razorpay Checkout must read `client_payload.key`, not `key_id`.
- **Cashfree:** subscribe to the dispute events. Orders need a valid phone number and at least
  INR 1.00.
- **PayU:** payments need an e-mail of at most 50 characters and a phone number, or the settings
  `default_email` and `default_phone`. Cardless EMI needs the billing postal code.

## Changes with migration 0023

- **New events you may see:** `payment.capture_failed` can now arrive for a `succeeded` payment whose
  capture the provider took back, and `payment.succeeded` again if it captures later. Make your
  handlers idempotent per payment.
- **Stripe** payments waiting for the customer are now really closed at Stripe when you cancel them
  or they expire. A restricted key needs write access to Checkout Sessions and PaymentIntents.
- **`auto_refund_duplicates`** now also refunds an order paid twice at Razorpay.

## Changes with migration 0024

- **Owners get alert e-mails.** Live [alerts](alerts.md) go to the account's owners by e-mail until
  you add an alert channel. Problems that already exist, such as undelivered webhooks of the last 7
  days, are reported within a minute of the upgrade.
- **Large databases:** the migration builds an index on `payment_attempts`, which blocks payments
  while it runs. With many attempts, build it beforehand:

  ```sql
  CREATE INDEX CONCURRENTLY IF NOT EXISTS payment_attempts_unknown
    ON payment_attempts (tenant_id, environment, created_at) WHERE status = 'unknown';
  ```
- **Deactivating a payment link** that is already `completed` no longer changes its status.

## Changes with migration 0025

- **Every connection starts its [check](connection-check.md) unfinished.** Normal traffic completes
  it: only payments, webhooks, status lookups and refunds after the upgrade count. Until then live
  connections show a warning in the dashboard; payments are not affected.
- **Live connections added in the dashboard start switched off for customers.** Test and enable
  them, or clear the option in the last step. The API still creates `active` connections.

## Changes with migration 0026

- **[Payouts](payouts.md) are read from Cashfree and PayU too**, with the keys you already use. If you
  restrict outgoing traffic, allow `info.payu.in` (live) and `apitest.payu.in` (test).
- **`settlement.reported` is also sent when a payout changes**, for example from on the way to paid.
  Its object has a new field `state`.
- **Payouts already read are kept.** Records that older versions wrongly stored as a transaction of a
  Stripe payout are removed.

## Disputes are sent to the provider

- **[Dispute answers](disputes.md) now reach Stripe, Razorpay and Cashfree.** Before, evidence and
  acceptances were only recorded in PayMesh. Check open disputes in the provider's dashboard: an older
  answer was never sent.
- **Other providers refuse an answer** with `capability_not_supported`, where it used to be recorded
  silently. Answer in the provider's dashboard, then send `handled_externally: true`.
- **Accepting a dispute under review** works only with `handled_externally: true`.
- **Stripe:** a restricted key needs write access to Disputes and Files. If you restrict outgoing
  traffic, allow `files.stripe.com`.
- **Your proxy:** evidence files may have 4 MiB. Raise the body limit of `/v1/admin/files` to 4200 KiB and
  the response timeout of `/v1/disputes/{id}/evidence` to 100 seconds, as in `deploy/`.

## Changes with migration 0027

- **Razorpay and Cashfree payments on the hosted page now work.** Before, payment links, `checkout_url`
  pages and the dashboard's test payment could not open their checkout. Apple Pay and Google Pay through
  Stripe, and PayU's form in Chrome, are fixed too. Nothing to configure, but Cashfree blocks domains
  that are not whitelisted: add the domain of your PayMesh server.
- **[Recurring payments](recurring-payments.md)** with Razorpay, Cashfree and Stripe need new webhook
  events, listed in the guide.
- **Debits before a mandate's `start_at`** are refused with `mandate_not_active`.
- **A mandate the customer paused** can no longer be resumed by you.
- **Mandates are looked up at the provider once a day.**

## Changes with migration 0028

- **[Subscriptions](subscriptions.md)** are new: plans, automatic billing and retries. Nothing changes for
  mandates you debit yourself. The migration only adds tables.
- **Keys with `mandates:write`** can now create subscriptions too.
- **New webhook events** start with `subscription.` and `subscription_charge.`. Endpoints that receive all
  events get them as soon as you use subscriptions.

## Changes with migration 0029

- **Customers can [pay a failed subscription charge](subscriptions.md#failed-payments) themselves.** The
  e-mails of `notify_customer` now contain the link, and charges have the field `pay_url`. Charges that failed
  before the upgrade get it when a debit fails again.
- **Retry and void of a charge** answer 409 while the customer is paying it.
- **The sandbox refuses `first_payment`** when you create a mandate, like every real provider. Before, it
  accepted the field but charged nothing. It also declines debits of amounts that end in `17`.

## Recurring payments with PhonePe and Adyen

No migration. These [connections](recurring-payments.md#set-up-your-provider) can now take mandates: PhonePe
needs AutoPay and more webhook events, Adyen one more role for the API user. A mandate without `connection_id`
uses the first connection that can do it, which may now be one of them.

## Changes with migration 0030

- **[Approval links](recurring-payments.md#2-let-the-customer-approve) keep working until `approve_by`.** A declined or
  expired approval no longer ends a new mandate or its subscription at once: the customer can try again,
  and you get `mandate.expired` later instead of `mandate.failed`. Set `approve_by` for a shorter time.
- **`POST /v1/mandates/{id}/revoke` withdraws a mandate that is not approved yet.** Before, it answered 409.
- Mandates created before the upgrade behave as before.

## Customers manage their subscriptions

No migration. Subscriptions have a [page for the customer](subscriptions.md#the-customers-page), where they **can
cancel unless you switch that off** (`subscription_self_cancel`). `notify_customer` sends two more e-mails: when the
subscription starts, and when the customer cancels it.

## Receipts and fixes for recurring payments

No migration.

- **Every paid payment has a `receipt_url`**, a page the customer can print. Receipts by e-mail are off until you
  turn them on in **Settings** (`email_receipts`). A receipt is not a tax invoice.
- **An overdue retry is no longer debited** together with the next period. The charge becomes `unpaid`.
- **A revocation stops debits at once**, even if the provider does not answer.
- **`manage_url` needs the scope `mandates:write`.**
- **UPI subscriptions count their dates in India's time zone** when you create them, whatever your account uses.
- `failure_code` can be `cancelled`.

## Changes with migration 0031

- **Authorizations follow the provider.** A payment whose authorization is voided or lapses at the provider now
  becomes `cancelled` or `expired`, with the event. Payments left `authorized` by earlier versions are
  corrected within a day, so you may get some of these events for old payments.
- **A capture whose answer was lost** ends with `payment.capture_failed` if the provider never got it, and you
  can capture again.
- **Bank debits and net banking payments stay `processing`** for up to 21 days while the provider says they are under
  way. Before, they expired after about 90 minutes.
- **Events of a disabled webhook endpoint** go to its dead-letter queue for 30 days. An endpoint is disabled only after
  a delivery has used up its retries.
- **API keys** with a refund limit, an expiry date or an IP allowlist can no longer create keys. Only owners and admins
  can roll secret keys.
- `GET /v1/events/stream` ends after 10 minutes. Connect again with `Last-Event-ID`, as after any interruption.

## Changes with migration 0032

- **API keys:** the scope `platform:act_as` must be named. A key with `platform:*` can no longer act for sub-tenants:
  create a new one as owner. You can only roll a key that you could also create. A key with limits can still roll
  itself, but cannot invite or change users.
- **Password reset links** stay valid for 30 minutes even when another one is asked for. A password change ends them all.
- **A lost authenticator app** can be replaced under Settings, Security, after signing in with a recovery code.
- **Sign-in** answers 503 with `Retry-After` while too many passwords are being checked at once.
- **E-mails** are kept and retried for about a day when the mail server refuses your login or has no STARTTLS.
- **Removed users** who had been disabled can be invited again.
- **Amounts typed in the dashboard with a decimal comma** were read too high before ("12,50" as 1,250.00). Check plans,
  payment links, mandate limits and refund limits made that way. They are refused now.
- **Embedded checkout** (`checkout.js`) showed amounts in RSD, ALL, IQD and similar currencies 100 or 1000 times too
  high. The charge was right. If you pin its `integrity` hash, use the new one from `dist/checkout.js.sri`.
- **Date filters and exports** in the dashboard use your account's time zone.
- **New alerts:** `refunded_twice` and `money_held`. Reconciliation runs show how many provider records could not be read.

## Changes with migration 0033

- **Rolling upgrades:** replicas stay ready while the database is ahead of them. This works from the upgrade after
  this one: replicas of earlier versions still turn unready when the migrations have run.
- **Migrations have no time limit any more.** One that finds a table in use gives way after 5 seconds and tries again,
  10 times.
- **Large audit logs:** the migration builds an index on `audit_events`, which blocks every audited change while it
  runs. Build it [beforehand](#migrations-that-build-indexes).
- **`daily_amount` caps** count each currency separately. What was counted before the upgrade still counts for every
  currency until the UTC day ends. Until all replicas are upgraded, old ones do not see the payments of new ones, so a
  cap can be exceeded.
- **Risk rules:** `fail_mode` is no longer returned when the rules do not set it; `effective_fail_mode` is. Check it if
  you use the `risk_fail_mode` setting: saving the rules in the dashboard used to store `open`.
- **Rules that cannot work** (`all` next to `any`, an e-mail looked up in an IP list) are refused when you save. Stored
  ones keep working as before, except that a wrong list no longer switches off the other rules.
- **Audit check:** rows written from a link-local address (`fe80::`) were reported as modified. Run
  `paymesh audit verify` on the server that wrote them: it needs the name of its network interface.

## Changes with migration 0034

- **[Invoices](invoices.md):** nothing changes until you set up `invoicing`. Customers gain `tax_id` and `address`.

## Changes with migration 0035

- **Analytics days are your account's days.** Daily charts and summaries of whole days start at midnight in the
  account's time zone (they were UTC days). After the upgrade PayMesh counts the days of earlier payments again in
  the background, a few thousand attempts a minute; until then older days look empty. If you change the time
  zone later, days counted before keep their dates. Hourly figures stay in UTC hours.

## Changes with migration 0036

- **Plan changes can be prorated** (`"proration": "next_payment"`). Without it nothing changes. Subscription charges
  gain `lines`, and a charge can be 0 when a credit pays it.

## Changes with migration 0037

- **Before upgrading from a version older than 0035 on a large database:** migrations 0035 and 0036 check a new
  rule on every row of `analytics_rollups` and `subscription_charges` while those tables are locked. Upgrade in a
  quiet period.
- Subscriptions billed before 0036 get the price their running period is paid at, so a prorated change credits it.

- **[Coupons](subscriptions.md#coupons)** for subscriptions. Nothing changes until you create one.

## Changes with migration 0038

- **Adyen settlement reports are downloaded** when a connection has a Report user's key (`report_api_key`).
  Reconciliation runs gain the origin `provider_report`.

## Changes with migration 0039

- **[Payment links](payment-links.md)** gain `reference`, payment in parts, reminders, `PATCH`, `activate`,
  list filters and the events `payment_link.paid`, `payment_link.completed` and `payment_link.expired`.
  Existing links keep working unchanged.
- A link's `uses` now also counts a payment that succeeded after its checkout session had expired, as the money
  was received; before, it was only logged. A payment counts once captured: an authorized payment of a link with
  `max_uses` used it up at once before. `amount_paid` is filled in from the links' completed sessions.

## Changes with migration 0040

- **[Revenue metrics](subscriptions.md#revenue-metrics)** for subscriptions: MRR and its movements. Subscriptions
  that count at the upgrade get their MRR and one `new` movement at their first charge; their earlier history is
  not rebuilt. The migration adds a column and a partial index (empty in normal operation) to `subscriptions`. During a rolling upgrade, replicas of the
  previous version do not record MRR; the billing sweep of the new version corrects what they changed.

## Changes with migration 0041

- **[Payment links](payment-links.md#the-customer-chooses-the-amount)** can let the customer choose the amount
  (`amount_type: customer_choice`). Existing links are `fixed` and unchanged.

## Changes with migration 0042

- **Passkeys.** Dashboard users can add a passkey (Settings → Security) and sign in with it, without their
  address or password. Security keys added before stay second factors only; add them again as a passkey to sign
  in with them. Nothing changes for users who do not add one.

## Changes with migration 0043

- **[Customer portal](customer-portal.md):** `POST /v1/customer_portal/sessions` opens a page where one customer
  sees their subscriptions, payments and invoices and removes saved cards. Nothing changes until you use it.

## Changes with migration 0044

- **[Customer data exports](customer-data.md#a-request-to-see-their-data):** `POST /v1/customers/{id}/data_export`
  collects one customer's personal data for an access request. Exports allow the format `json` for it.
- **New events** `payment_method.attached` and `payment_method.detached`. Endpoints subscribed to `*` or
  `payment_method.*` receive them.

## Changes with migration 0045

- **[SMS and WhatsApp messages](customer-messages.md)** through your own provider: add a message endpoint and
  payment links, reminders, subscription notices and receipts also go to the customer's phone. Nothing is sent
  until you add one. `customer_notify.phone` of payment links is now used.

## Changes with migration 0046

- **[Payment pages](payment-pages.md):** public pages at `/page/*`, which a proxy in front of PayMesh must pass on
  like `/pay/*`. Nothing changes until you create one. Create the first one when every replica and worker is upgraded:
  an old one does not mark orders as paid and does not hold stock.
- **[Bulk payment links and refunds](bulk-operations.md):** `POST /v1/batches`, made by the worker.
- **New events** `payment_page_order.paid` and `batch.completed`. Endpoints subscribed to `*` receive them.
- The analytics breakdown by `source` has a new value, `payment_page`.

## Changes with migration 0047

- **[Discount codes on payment pages](payment-pages.md#discount-codes):** coupons get `applies_to`; the coupons you
  have keep `["subscriptions"]`, so they are not usable on pages until you add `payment_pages`. Pages get
  `allow_coupons`, off for the pages you have. Upgrade every replica before you turn it on: an older replica does
  not count a code's use when it records the payment.

## Changes with migration 0048

- **[Scheduled reports](reports.md):** summaries and exports e-mailed to members of the account. Nothing is sent
  until you schedule one.

## Changes with migration 0049

- **[UPI QR codes](qr-codes.md):** codes customers scan to pay, made at Razorpay or the sandbox. Payments get
  `qr_code_id`. The migration adds that column (instant) and an index on it: building the index reads `payments` once,
  and writes to `payments` wait until it is done (seconds for millions of payments). Run it at a quiet time if
  `payments` is very large.
- Adapters: contract 2.11 adds the optional `QRCoder` interface; adapters built against 2.10 load unchanged.

## Changes with migration 0050

- **[Virtual accounts](virtual-accounts.md):** account numbers (and UPI IDs) customers pay into by bank transfer,
  opened at Razorpay or the sandbox. Payments get `virtual_account_id`, and bank transfers
  `payment_method.details.bank_transfer`. As with 0049, the index on the new column reads `payments` once while writes
  to it wait.
- Adapters: contract 2.12 adds the optional `VirtualAccounter` interface; adapters built against 2.11 load unchanged.

## Changes with migration 0051

- **[Transfers](transfers.md):** parts of captured payments sent to recipient accounts (Razorpay Route linked
  accounts, or the sandbox). New tables only; `payments` is not changed.
- Adapters: contract 2.13 adds the optional `Transferrer` interface; adapters built against 2.12 load unchanged.

## Changes with migration 0052

- **[Split plans](transfers.md#split-automatically-split-plans):** `transfers` on payments, checkout sessions and payment
  links. Adds a nullable column to `checkout_sessions` and `payment_links` (instant) and a table for the plans of
  payments.

## Changes without a migration (phase 48)

- **[Transfers at Cashfree](transfers.md):** Easy Split vendors as recipients. Adapter contract 2.14 adds
  `TransferCaps.Idempotent` and `TransferCaps.MinDelay`; adapters built against 2.13 load unchanged.

## Changes with migration 0053

- **[Refunds that take transfers back](transfers.md#refunds):** `reverse_transfers` on refunds,
  `GET /v1/refunds/{id}/transfer_reversal`, event `refund_transfer_reversal.failed`. Adds a nullable column to
  `transfer_reversals` (instant) and a table for the refunds' reversals.

## Changes with migration 0054

- **[Statements of recipients](transfers.md#statements):** `GET /v1/transfer_entries`, `GET /v1/transfer_totals`, and the
  export objects `transfers` and `transfer_entries`. Adds a table filled from the transfers and reversals you already
  have, and a trigger on `transfers` that keeps it. Changes to transfers wait while the migration runs; payments do not.

## Changes with migration 0055

- **[Split plans on subscriptions, payment pages and mandate debits](transfers.md#payment-pages-and-subscriptions):**
  `transfers` when they are created and, for the first two, on `PATCH`. Adds a nullable column to `subscriptions` and
  `payment_pages` (instant).
- **Scopes:** `transfers` now needs `payments:write` everywhere it can be given. A restricted key with only
  `payment_links:write` or `checkout:write` gets `403` when it creates a split payment link, batch of links or checkout
  session; add `payments:write` to such keys before the upgrade.
- A split plan for a connection that is disabled is refused when it is saved.
- Adapters: contract 2.15 adds `TransferCaps.MandateDebits`; adapters built against 2.14 load unchanged, and take no split
  plans on mandate debits until they declare it.

## Changes with migration 0056

- **[A split per item of a payment page](transfers.md#a-split-per-item-of-a-page):** `transfers` on `items`. Adds a nullable
  column to `payment_page_items` (instant). During a rolling upgrade, replicas of the previous version do not know
  these plans: an order they take is split by the page's plan only. Give items their plans once every replica is upgraded.
- **Payment links:** `PATCH /v1/payment_links/{id}` takes `transfers`, to replace or end the [split
  plan](transfers.md#split-automatically-split-plans).
- **[Bulk refunds](bulk-operations.md):** rows take `reverse_transfers`, and the dashboard's CSV a column of that name. It
  needs `payments:write`, when the batch is made and when it runs; so do links with `transfers`.
  During a rolling upgrade a replica of the previous version can run the batch and would make the refund without taking
  the transfers back: use it once every replica is upgraded.

## Provider setup in the dashboard

No migration. Existing connections keep working unchanged.

- New credentials are checked for the provider's format: a key of the other environment, or one with a space or
  line break at its end, answers `invalid_format`. A script that sends such values must be corrected.
- Stripe and Adyen connections can be created without the webhook secret. Add it with
  `rotate_credentials`; until then their webhooks are refused.
- Adapters: contract 2.16 adds `help`, `prefixes`, `pattern` and `after_webhook` to credentials and `setup` to the
  [manifest](adapter-development.md#manifest). All are optional; adapters built against 2.15 load unchanged.

## Live connections are proved before customers use them

No migration.

- `POST /v1/admin/connections` in live answers `connection_not_verified` unless it sends
  `"status": "disabled_for_new_payments"`, or `"skip_check": true` with a `skip_check_reason`
  (10 to 500 characters). Scripts that create live connections must send one of them.
- `POST /v1/admin/connections/{id}/enable` on a live connection does the same until its
  [connection check](connection-check.md) has passed.
- Connections that are active now stay active. Test connections are not affected.
- SDKs: `EnableSkippingCheck` (Go), `enableSkippingCheck` (Node, Java, PHP), and
  `enable(id, skip_check=True, skip_check_reason=...)` (Python).

## Go-live report

No migration, no breaking change.

- New: `GET /v1/admin/go_live` and the dashboard page **Go live**. They check the live environment and the
  server settings and list what passes, what is worth fixing and what must be fixed before real payments.
  It reads live mode whatever mode the request is in, so test-mode API keys are refused (`permission_denied`).
- SDKs: `Admin.GoLive.Get` (Go), `admin.goLive.get()` (Node), `admin.go_live.get()` (Python),
  `admin().goLive().retrieve()` (Java) and `admin->goLive->retrieve()` (PHP).

## Go-live from the command line

No migration, no breaking change.

- New command `paymesh go-live` (live secret key): prints the go-live report and exits 3 while
  something must be fixed; `--strict` also fails on warnings, `--json` prints the raw report.
- `paymesh doctor` adds four warnings, `ready for live payments: ...`, for the server items of the
  report. They never make doctor fail.
- The dashboard Home page shows a notice to owners, admins and developers while the go-live report
  has an item that must be fixed.

## Outside monitoring

No migration, no breaking change.

- New settings `PAYMESH_HEARTBEAT_URL`, `PAYMESH_HEARTBEAT_FAIL_URL`, `PAYMESH_HEARTBEAT_INTERVAL` and
  `PAYMESH_HEARTBEAT_MAX_LAG` ([outside monitoring](alerts.md#outside-monitoring)). Off until the URL is set.
  A plain-http URL to another host, or one with a password in it, now stops the server from starting.
- The go-live report and `paymesh doctor` add the item **Outside monitoring**, a warning while no heartbeat is set.
- Helm: `heartbeat.enabled`, `heartbeat.failUrl`, `heartbeat.interval`, `heartbeat.maxLag`; Secret keys
  `heartbeat-url` and `heartbeat-fail-url` (or `secrets.heartbeatUrl` and `secrets.heartbeatFailUrl`).
- New metrics `paymesh_heartbeat_pings_total{result}` and `paymesh_heartbeat_last_ok_timestamp_seconds`.

## Faster batches

No migration, no API change.

- [Batches](bulk-operations.md) make four rows at a time instead of one. Rows about the same payment or `order_id`
  are still made in row order, and refund limits count every row.
- A server makes at most a quarter of `PAYMESH_DATABASE_MAX_CONNS` batch rows at once (5 with the default 20). Raise
  the pool if large batches and payments share a small one.

## Changing API keys (migration 0057)

Migration 0057 adds a small index on `api_keys`; it builds in well under a second.

- `PATCH /v1/admin/api_keys/{id}` (and **Edit** in **Developers → API keys**) changes a key's name, `daily_refund_limit`
  and IP allowlist. See [refund rules](refunds.md#rules) for who may lift a limit.
- Rolling a key no longer starts a new refund budget: after the upgrade, the refunds of the old key count towards the
  new key's limit.
- A batch created with an API key carries on after the key is rolled with an overlap, and stops when the new key is
  revoked. A roll with no overlap still stops it. Keys rolled before the upgrade do not hand their batches over.

## Customers update their details in the portal (migration 0058)

Migration 0058 adds a column with a default to `customer_portal_sessions`; it runs at once.

- `allow_details_update: true` on `POST /v1/customer_portal/sessions` lets the customer change their name, e-mail
  address, phone number, tax number and billing address on the portal page. Links created before the upgrade do not.
- `GET /v1/customer_portal/sessions?customer=…` lists a customer's links; each now carries `status`,
  `allow_details_update` and `last_used_at`.
- A new event, `customer.updated`, is sent when a customer's details change, also through `PATCH /v1/customers/{id}`.
  Endpoints subscribed to `*` receive it from now on; ignore unknown event types as before.

## Daily plans (migration 0059)

Migration 0059 replaces a check constraint on `plans`, a small table; it runs at once.

- `frequency: "daily"` is accepted on `POST /v1/plans`. The `frequency` of plans and subscriptions, also in
  `subscription.*` events, can now be `daily`: accept it where you list the values.
- Nothing changes for existing plans.

## Payment page items go back into stock (migration 0060)

Migration 0060 adds a column with a default and a check to `payment_page_order_lines`; the check reads the table
once, which takes a moment on millions of order lines.

- `POST /v1/payment_page_orders/{id}/restock` (and **Return to stock** on a page's orders) puts items of a paid order
  back into stock. See [payment pages](payment-pages.md#put-items-back-into-stock).
- Order lines, also in `payment_page_order.paid` events, carry `restocked` (0 until items go back).

## Security hardening (migration 0061)

Migration 0061 adds a nullable column to `idempotency_records` (no table rewrite). This release changes some
behaviour on purpose:

- **Idempotent replays go only to the original caller.** A request that repeats an `Idempotency-Key` gets the stored
  response only from the API key or user that first sent it (or a key rolled from that key). Another caller gets `422
  idempotency_key_reused`. Records stored before the upgrade replay as before.
- **Return links are signed.** The address a provider sends the customer back to carries an `rt` signature that lasts
  2 hours. Without one (old links of payments started before the upgrade, or a copied clean address), the customer
  lands on the page only in the browser that holds the page cookie; others see the "open the link you were sent"
  page. The payment itself is not affected.
- **Refunds and transfers respect chargebacks.** Lost, accepted and open disputes reduce what can be refunded
  (`payment_not_refundable` with `reason: charged_back`). A disputed payment is not transferred until the dispute is
  won.
- **Webhooks for another order are checked.** A provider webhook that would mark an attempt paid but names another
  provider order, or less money than the attempt, is not applied; PayMesh asks the provider instead.
- **More checks on some routes.** `POST /v1/admin/connections/{id}/test_payment` needs `checkout:write` as well as
  `connections:write`, and in live a recent re-authentication. Creating a live webhook endpoint, rotating its secret
  or changing its URL needs a recent re-authentication from dashboard users. Filtering customers by `email` or
  `phone` needs `customers:read_pii`. `GET /v1/admin/report_recipients` masks e-mail addresses for test-mode API keys.
- **Suspended accounts take no new payments**, whatever starts them (hosted pages included).
- **Payment pages budget wrong discount codes** per client and per account: see [known limitations](../operations/known-limitations.md#security-and-privacy).
- **Operations:** `paymesh backup restore` refuses an unencrypted `paymesh-backup/1` archive unless you pass
  `--allow-unencrypted-legacy`. The Helm chart fails with `ingress.enabled` and no `config.trustedProxies`. In
  development mode, `serve` refuses to start without `PAYMESH_SECRET_PEPPER` unless `PAYMESH_PUBLIC_BASE_URL` is
  localhost. The Compose Prometheus no longer enables its lifecycle endpoints.

## Moving a subscription to another mandate (migration 0062)

Migration 0062 adds three nullable or defaulted columns and a partial unique index to `subscriptions`; the index
build reads the table once.

- `POST /v1/subscriptions/{id}/mandate_change` and `.../mandate_change/cancel` move a subscription to another
  mandate. See [subscriptions](subscriptions.md#change-the-mandate).
- Subscriptions, also in `subscription.*` events, carry `pending_mandate` while a move waits for the customer.
- A subscription whose mandate is revoked while a move waits is paused (`pause_reason: mandate`) instead of
  cancelled, and cancelled only if the new mandate is not approved.
- A subscription cancelled at the end of its period with a prorated difference still owed (`pending_amount` above 0)
  now debits that difference on the last day, as a last charge, and ends once it is settled. Until then
  `next_billing_at` is absent and the subscription cannot be changed, paused or un-cancelled.

## Security hardening, second round (migration 0063)

Migration 0063 builds an index on `payments` (mandate debits). On a large installation, build it beforehand as
described in [Migrations that build indexes](#migrations-that-build-indexes):

```sql
SELECT format('CREATE INDEX CONCURRENTLY %I ON %s (tenant_id, environment, mandate_id, created_at) WHERE mandate_role = ''execution''',
  inhrelid::regclass || '_mandate_executions', inhrelid::regclass) FROM pg_inherits WHERE inhparent = 'payments'::regclass \gexec
```

Behaviour that changes on purpose:

- **One mandate debit per frequency period.** `POST /v1/mandates/{id}/executions` answers `409 mandate_not_active`
  with `details.reason: frequency_exceeded` while another debit of the period has not failed. `as_presented`
  mandates are not affected. See [`mandate_not_active`](../reference/errors/mandate_not_active.md).
- **Refunds and transfers** count only chargebacks that took money, in the payment's currency: early warnings
  no longer block a refund. Transfer plans of a payment with an open chargeback wait instead of failing.
- **Webhooks** in another currency than the attempt's are not applied; PayMesh asks the provider. Razorpay
  payments made without an order no longer match an attempt through their notes.
- **Reconciliation file runs** no longer change payment or refund state; they ask the provider and leave the
  item open.
- **Limits:** `GET /v1/events/stream` allows 5 streams per key or user and 20 per account (429 beyond);
  refused credentials are limited to 30 a minute per address; `POST /v1/exports` allows 3 queued or running
  exports and 366 days; sign-in is also limited per network.
- **Mandate return links** last until the approval deadline plus 1 hour; the provider SDK page uses one too.
- **Operations:** `paymesh backup verify --scratch-database-url` needs `--allow-unencrypted-legacy` for a
  `paymesh-backup/1` archive. The Helm chart also refuses a LoadBalancer or NodePort service without
  `config.trustedProxies` (or `service.externalTrafficPolicy: Local`), and any `/0` trusted range. Development
  mode without a pepper needs a loopback `PAYMESH_HTTP_ADDR` too; `paymesh sandbox start` now listens on
  `127.0.0.1:8080` unless you set it. Plugin manifests need an https `docs_url`.
- **SDKs:** all five refuse an `http://` base URL for hosts other than localhost (opt out with
  `allowInsecureHttp` or your language's equivalent), and empty, `.` or `..` ids.

## Changing a subscription's frequency

No migration. `PATCH /v1/subscriptions/{id}` now accepts a `plan_id` of another frequency (it answered 400
before): see [subscriptions](subscriptions.md#change-the-frequency). `plan_change_preview` returns `frequency`.

## Changes with migration 0064 (security review, third round)

Migration 0064 adds `payments.debit_at` (a column without a default; no table rewrite).

- **Mandate debits** are counted toward the one-per-period limit by their debit date, so a scheduled debit
  dated in the next period counts there. Subscription debits are no longer held to the limit.
- **Coupons** that apply to `payment_pages` need `payments:write` or `payment_links:write` as well as
  `mandates:write`, to create or update. Restricted keys that made such coupons need the extra scope.
- **Exports:** `POST /v1/admin/exports`, its download, and export report schedules need the read scope of
  each exported object (for example `customers:read` to export customers). 403 `permission_denied` otherwise.
- **Invoices and credit notes** made with an `Idempotency-Key` record it in the same transaction, so a retry
  after a crash returns the first one.
- **Transfers** whose outcome stayed unknown keep counting toward the payment's amount.
- **Refused credentials** no longer lock out a key accepted in the last 15 minutes from the same address.
- **Subscription mandate moves:** a mandate another subscription is moving to cannot be used for a new
  subscription; the new mandate must cover the next payment including an owed prorated change.

## Changes with migration 0065 (credit refunds, security review, fourth round)

Migration 0065 adds the table `subscription_credit_refunds` and the column `subscriptions.period_frequency` (no
default; no table rewrite).

- **New:** `POST /v1/subscriptions/{id}/refund_credit` and `refundable_credit` on subscriptions: see
  [subscriptions](subscriptions.md#refund-a-credit).
- **Subscriptions:** after a change of frequency, prorated plan changes are refused until the first period of
  the new schedule is billed.
- **Refund limits** of keys and support users, and the live re-authentication threshold, are one budget summed
  across currencies. The limit error no longer has `details.currency`.
- **Disputes** reported in another currency than their charge block refunds of the whole charge.
- **Transfer reversals** of partial refunds use the cumulative share: they may take back 1 minor unit more than
  before, never more than the refunded share of the transfer.
- **Receipt pages** no longer link to the invoice. Send invoice pages from the API or the portal.
- **Customer message endpoints:** creating, updating or deleting one needs `customers:read_pii` and
  `mandates:write` too, and in live a recent password confirmation. The developer role can only test them.
- **Connections:** in live, changing settings, `enabled_methods` or `allow_experimental` needs a recent password
  confirmation (`reauthentication_required`). A Cashfree `hosted_checkout_url` must be on a Cashfree host; one
  stored elsewhere is ignored and customers get the SDK hand-off. Re-save it on a Cashfree host.
- **Webhooks and events:** restricted keys can only subscribe to, list, read and redeliver events of resources
  they may read; `*` needs every read scope.
- **Invitations:** `invite_url` is returned only when the invitation is not e-mailed.
- **Hosted pages:** `POST /checkout/subscription/{id}/{action}` answers 404 for anything but `cancel` and `keep`.
- **Caddy:** a custom Caddyfile should add `delete rt` to its access-log query filter.

## After the upgrade

- `/health/ready` returns 200 on every replica (it checks that the migrations have run).
- `paymesh migrate status` shows the expected version.
- Error rate, `paymesh_attempts_unknown` and outbox lag are normal.
- Create a sandbox payment in the test environment, or let your synthetic check run.

## Rollback

1. If the release's migrations are backward compatible (expand phase), roll back the binary or
   image only.
2. Otherwise, follow the release notes: stop PayMesh, restore the pre-upgrade backup, deploy the
   previous version. Then resolve in-flight payments: run sync on unknown attempts and a
   reconciliation for the affected period, because providers may have processed requests after
   the backup was taken.
3. See the [bad migration runbook](../operations/runbooks/bad-migration.md).
