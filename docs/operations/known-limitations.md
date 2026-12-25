# Known limitations

This page lists what the current release does not do, or does not yet prove, so operators can
decide before going live. It is part of the release evidence bundle (spec 17 §17.2) and is
updated with every release.

## Payment providers

- **Real-provider adapters are `experimental`.** Stripe, Adyen, Razorpay, Cashfree, PayU and
  PhonePe pass the offline conformance suite against fixtures written from the providers' documentation
  (reviewed 2026-12-19). None has passed the
  full conformance suite against a provider test account, so every capability except the sandbox's is "declared,
  not verified" in the [capability matrix](release-evidence.md). Do not use them for live
  payments before a passing `paymesh adapter test --suite full --live-test-account` report. These
  [live tests](../guides/adapter-development.md#live-tests) exist for all six and only need your
  test keys: `sh scripts/test-providers.sh`. On 2026-12-20 Razorpay's and Stripe's live tests
  passed with real test accounts, as did a card payment through the checkout of each; the other four and the delivery of
  webhooks by the providers themselves are still unproven. On 2026-12-19 all six real test servers were called with
  made-up keys: each was reached and its refusal was recognised as wrong credentials. The
  [connection check](../guides/connection-check.md) shows what your own account has proved.
- **3-D Secure re-attempts only where the connection can request 3DS.** After an
  `authentication_required` soft decline, PayMesh re-attempts once with 3DS on Stripe, Adyen and
  sandbox connections. The India adapters cannot request it per payment (their hosted pages
  always authenticate), so there the decline stays final. Saved-card payments and mandate
  executions are never re-attempted.
- **An order paid twice at Cashfree or PhonePe cannot be refunded from PayMesh.** These providers
  refund orders, not single payments of an order. PayMesh flags the duplicate
  (`payment.duplicate_detected`); refund it in the provider's dashboard.
- **Only Stripe, Cashfree and sandbox pages can be closed.** After a decline the customer can often
  try again on the same provider page. Before PayMesh sends the customer elsewhere it closes that
  page. At the other providers it stays open, so a customer who pays both is charged twice: turn on
  `auto_refund_duplicates`. A second checkout session for the same `order_id` closes the page of the
  first; a new payment with another `order_id` does not.
- **[Payouts](../guides/payouts.md) are not read automatically from PhonePe**, whose pages describe no API
  for it: upload its reports. Adyen's are downloaded when the connection has a Report user's key; the
  download address of live reports (`ca-live.adyen.com`) is taken from the test example [Unverified].
- **Payout reports are untested with real accounts.** Cashfree's test environment returns no
  transactions for a payout. PayU does not document the time zone of its payouts (India time is
  assumed) or the sign of refunds.
- **PayMesh cannot see your bank account.** Whether a payout arrived is something you mark yourself.
- **[Disputes](../guides/disputes.md) are answered through PayMesh at Stripe, Razorpay, Cashfree and
  Adyen.** At Adyen an answer whose result was lost can be sent again after five minutes, because Adyen
  cannot be asked for a dispute's status. Adyen's pre-arbitration calls need Adyen's approval and are
  not offered. PayU and PhonePe disputes are not shown: PayU's dispute webhooks carry no signature, and
  PhonePe documents none.
- **[Recurring payments](../guides/recurring-payments.md) do not work with PayU**, because its debit API is
  not documented well enough to rule out double charges. At the other providers they are untested
  with real accounts. A customer who approves at Razorpay in a tab
  they left open for more than a day has a mandate at Razorpay that PayMesh does not use. PayMesh cannot pause a mandate at the provider.
- **[Subscriptions](../guides/subscriptions.md#not-possible-yet) cannot take the first payment together with the approval.**
  [Daily plans](../guides/subscriptions.md#daily-plans) paid by UPI use an `as_presented` mandate and are retried only once. A customer whose
  own payment of a failed charge was declined at Razorpay, PayU, PhonePe or Adyen might still pay on that
  provider's page after a retry; you are told to refund it.
- **[Invoices](../guides/invoices.md) are not e-invoices.** There is no IRN, e-way bill, cess, reverse
  charge or SEZ supply, and payments in other currencies are not converted to INR. A GSTIN that a
  customer enters on their invoice page is not verified.
- **[Revenue metrics](../guides/subscriptions.md#revenue-metrics) start at the upgrade** to migration 0040 and
  are kept per currency, never converted. MRR follows the price of the next payment, so a coupon's last discounted
  payment already shows the full price. Reactivation is per subscription: a customer who comes back with a new
  subscription counts as new.
- **Credits of prorated plan changes do not reduce an earlier invoice.** The credit appears on the next payment's
  invoice, shared out over its lines; a payment that a credit pays in full gets no invoice. A pending credit is
  dropped when a subscription ends. A difference still owed is debited on the last day of a subscription cancelled at
  the period end, but dropped when it is cancelled at once or its mandate ends. **[Legal review]**
- **[Moving a subscription to another mandate](../guides/subscriptions.md#change-the-mandate)** needs the customer's
  approval within 7 days, and is not possible while the subscription is `incomplete`. A debit already sent on the old
  mandate can still be taken during the 3 days before PayMesh revokes it.
- **Razorpay hides UPI mandates from accounts without `save_vpa`.** PayMesh then takes a paid approval as
  active after 30 minutes, and does not notice a lost cancellation webhook.
- **Cashfree's INR 1 approval payments** can show up in reconciliation as missing in PayMesh. The
  provider ID of a Cashfree debit in payout reports is an assumption.
- **[Plugins](../guides/plugins.md) speak JSON over HTTP, not gRPC** as spec 05 §5.6 says
  ([ADR 0006](../adr/0006-plugin-protocol-json.md)). PayMesh launches plugins on Linux and macOS only; elsewhere run
  them as sidecars. The egress proxy covers plugins PayMesh launches, and only if the network stops their direct
  traffic. A plugin's errors and restarts show in the operator's logs and metrics; merchants see only its state.
  Signatures are Ed25519 over the file's SHA-256, not Sigstore/cosign, and name no code or version, so an
  older signed file is accepted. The file is checked and then started by its path: keep it and its directory
  writable only by root. A plugin whose manifest changed is taken back only after PayMesh restarts.
- **Compiled-in adapters run with PayMesh's privileges.** Their egress allowlist is applied by the HTTP client
  they are given, not by the operating system: review their code, and run third-party code as a plugin.
- **Adyen notifications must carry one item each.** A notification with more than one
  `NotificationRequestItem` is refused, because its dedupe key would not cover every item.
- **Saving a card works with Stripe, Adyen and the sandbox only.** Elsewhere a payment with
  `setup_future_usage` ends in `routing_no_eligible_provider`. On Adyen, `off_session` is refused in
  INR, and a saved card is charged with the customer present only after Adyen Support enabled
  `skipCvcForOneClick` (setting `one_click_without_cvc`), and a card saved `on_session` is never charged
  `off_session`. A card Adyen stored for a payment whose success PayMesh already had, or after the
  connection's merchant account changed, may stay at Adyen. See
  [saved methods](../guides/saved-methods.md) for the reasons.
- **A capture Adyen took back cannot be repeated in PayMesh.** The payment stays `succeeded` with
  `capture_failed: true`. Adyen captures some of these again by itself; for the others, use its
  Customer Area.
- **Some payment fields reach only some providers.** `statement_descriptor`: Stripe and Adyen.
  Addresses: Stripe (shipping), Adyen and PayU (billing). EMI tenure: PayU. Installments: Adyen, in
  Brazil. Elsewhere the provider's page or dashboard decides.
- **Card number rules never match real payments.** PayMesh does not see card numbers, so
  `card.bin`, `card.fingerprint` and `velocity.*.card` match only in simulations.

## Operations

- **Rate limits are per process unless shared through PostgreSQL.** With
  `PAYMESH_RATE_LIMIT_STORE=memory` (the default, right for the single API process of Compose
  and systemd), N API replicas allow N times the configured limits. `postgres` (the Helm chart's
  default) shares them, but while the database fails or does not answer within 50 ms each
  request is decided by its own process's buckets again (watch
  `paymesh_rate_limit_fallback_total`). Buckets start full after a PostgreSQL crash or failover
  (the table is unlogged). The public page limits use the same store. The per-payment `sync`
  limit (once per 10 s) and the pacing of return-landing inquiries per payment are always per
  process.
- **Some list filters read the whole history.** A filter without an index that matches almost
  nothing (a currency or connection with few payments, for example) is slow with millions of
  payments. Narrow it with `created[gte]`.
- **A large default partition blocks new ones.** When `payments_default` exceeds 256 MB, monthly
  partitions are no longer created automatically, because that locks and scans the table.
- **Restores are single-process.** `paymesh backup restore` streams the decrypted archive into
  one `pg_restore` (no `-j`, which needs a seekable plaintext file). For large databases, use WAL
  archiving / point-in-time recovery as the primary restore path.
- **Backups are encrypted under the deployment KEK only.** There is no separate offline backup
  key: keep every retired master key for as long as backups wrapped by it are retained.
  `--old-master-key-file` accepts a local master key file; a backup wrapped by a different Vault
  Transit key needs that key configured as the KEK.
- **E-mail is plain text, in English, over SMTP.** SMS and WhatsApp go through
  [your own message endpoint](../guides/customer-messages.md), not a provider of PayMesh's; there is no push channel. With
  `PAYMESH_EMAIL_TRANSPORT=off` (the production default) nothing is sent: add a Slack, Teams or
  webhook [alert channel](../guides/alerts.md), and alert on the warning log line `webhook endpoint
  disabled automatically`. A message that cannot be delivered
  is retried for about a day and then stays, encrypted, as a failed job (`jobs_dead`).
- **[Payment links](../guides/payment-links.md) are e-mailed in live mode only**: at creation, when you send
  them again, and as reminders. By SMS or WhatsApp they go through [your message endpoint](../guides/customer-messages.md),
  also in test mode; reminders only for live links. Refunds do
  not reduce a link's `amount_paid`, and a payment PayMesh had given up on that succeeds later can take a link
  paid in parts above its amount. A link paid in parts holds a payment's amount from its start until it fails, so
  anyone with the link can hold what is due for as long as their payment runs. Reminders stop when customer
  retention erases the link's contacts.
- **Alerts come from the worker and the database.** When the worker, PostgreSQL or the whole server
  is down, PayMesh sends no alert itself: set `PAYMESH_HEARTBEAT_URL` so an
  [outside monitor](../guides/alerts.md#outside-monitoring) notices the missing pings, or alert on the
  [metrics](../reference/metrics.md). The heartbeat was tested against a local server, not the real
  monitoring services, and neither were Slack and Teams messages.
- **Tracing exports OTLP over HTTP with JSON only.** gRPC and protobuf are not supported. Webhook
  delivery spans are parented on the event's trace rather than linked; job spans start new
  traces; no trace headers are sent to providers or merchant endpoints.
- **Offline adapter tests block network access through proxy settings only.** A test that opens
  raw sockets is not stopped by `paymesh adapter test --suite offline`.

## Security and privacy

The [ASVS Level 2 checklist](../security/asvs-l2.md) lists the requirements still open. In
addition:

- **Passkeys.** Only keys added as a passkey sign in without a password; keys added earlier stay
  second factors. Attestation is not used to restrict which authenticators are accepted, so the
  "user verified" and "keeps the credential" answers of a passkey registration are the
  authenticator's own. Passkeys survive a password change or reset: remove unknown ones under
  Settings, Security. There is no autofill (conditional mediation) on the sign-in page. Changing the
  public domain makes registered keys and passkeys unusable (`PAYMESH_WEBAUTHN_RP_ID`); recovery codes
  still work.
- **Password lockout can be caused by others, for new browsers.** Anyone who knows a user's address
  can lock password sign-in for 15 minutes with ten wrong passwords. Passkey sign-in and browsers the
  user signed in from before keep working. Failed sign-ins are audited only in the user's default
  tenant.
- **A pepper rotation leaves unused values behind.** API keys, dashboard passwords and blocklist
  entries move to a new `PAYMESH_SECRET_PEPPER` only when they are used, because the values they
  were computed from are not stored ([rotating the secret pepper](pepper-rotation.md)). When the
  previous pepper is removed, the rest must be replaced (keys rolled, passwords reset, email,
  phone and VPA blocklist entries added again), and payment links sent before the rotation stop
  working. Dashboard accounts created before a pepper was set, or by `paymesh init`, keep the
  older unpeppered hash format until their next sign-in.
- **The breached-password check fails open.** With `PAYMESH_PASSWORD_BREACH_CHECK=hibp`, a
  timeout or error of the lookup service accepts the password (with a warning log). It needs
  outbound HTTPS to that service.
- **Dashboard activity keeps sessions alive.** Any authenticated request, including the
  dashboard's background refreshes, counts as activity for the idle timeout. The session list
  shows at most 100 sessions. Upgrading ends existing HTTPS sessions once (the cookie name
  changed).
- **Invitations without e-mail.** A tenant can invite an address nobody uses yet and so create
  its account; a later invitation from another tenant then needs that account's password. This
  cannot take over memberships, but the address is claimed.
- **Database protections can be turned off.** Production refuses a superuser or `BYPASSRLS` role
  and an unverified remote database connection, but both refusals have a setting to turn them
  off. A role that owns the tables is only a `paymesh doctor` warning. The Compose stack keeps
  plaintext on its private network.
- **Audit log deletion.** Deleting the newest audit rows is detected only against an anchor kept
  outside the database (`paymesh audit anchor`, the hourly `audit anchor` log line), so detection
  is bounded by the anchor interval. Losing the audit key makes the rows signed with it
  unverifiable. Rows written by a process without the master key are unsigned until a later
  signed row covers them.
- **Refund limits.** A platform key acting on sub-tenants has a separate budget in each
  sub-tenant; the limit (and the live re-authentication threshold) is one budget in minor units, summed across
  currencies, so refunds in several currencies share it. A change of a key's limit applies to refunds that start
  after it; one already being checked keeps the old limit.
- **Webhook replay after 400 days.** A provider scheme without a signed timestamp can be replayed
  once its dedupe tombstone expires; it can only re-apply facts the payment already moved past.
  PayU's failure code and mode fields are not covered by its hash and are still read.
- **Payment links.** Payments already in flight when a link reaches `max_uses` can still
  complete, so `uses` can exceed `max_uses` by those payments.
- **[Payment pages](../guides/payment-pages.md).** A payment PayMesh had given up on that succeeds later can sell
  more of an item than its `stock`; it is logged. Refunds do not restock by themselves:
  [put the items back](../guides/payment-pages.md#put-items-back-into-stock). An account can take an address (`slug`)
  that another account of the installation wanted. A discount code cannot be limited to one use per customer, since buyers on a page are guests.
- **[Batches](../guides/bulk-operations.md) make four rows at a time**, so a batch of 1,000 refunds still takes a
  quarter of the time of 1,000 refunds; refunds of one payment wait for each other. A batch created with an API key carries on with the key that replaced
  it in a roll with an overlap; a roll without one, or revoking the old key, stops it. Keys rolled before migration
  0057 do not hand their batches over.
- **Uploads are scanned only with ClamAV configured.** Without `PAYMESH_CLAMAV_ADDR` types are
  checked by content only. Files stored before it was set are not scanned later. It was tested
  against a simulated daemon, not a real one. The upload quota can be overshot by uploads in
  flight.
- **What erasure keeps.** `DELETE /v1/customers/{id}` and the customer retention job do not
  remove: dispute evidence, exports until they expire (7 days), the masked
  method details of payment attempts, data held by providers (or the sandbox provider), the VPA
  of mandate set-ups still pending, IP blocklist entries (kept in clear for CIDR matching),
  request-log IPs of merchant servers, and the unsalted SHA-256 request hashes of idempotency
  records. Payments in flight lose the customer data failover would need. Payment data given
  inline without a customer object is removed only by the retention period, not by a DELETE.
  An erasure that is interrupted is completed in the background.
- **Invoices keep the buyer's details after an erasure.** The buyer's name, GSTIN and address on
  issued [invoices](../guides/invoices.md) stay readable (to `customers:read_pii` holders) after
  `DELETE /v1/customers/{id}`: tax law requires keeping issued invoices as they were issued.
- **A provider's return link opens the page for a while.** The signed address a provider sends the
  customer back to works in any browser for 2 hours after a payment starts, and for a mandate until its
  approval deadline plus 1 hour (at most 30 days); after that, and without the signature, only the
  browser holding the page cookie gets in. A copy from browser history meanwhile is a key to the page.
  Cashfree takes return addresses of at most 250 characters: with a very long public base URL the
  signature is left out (and logged).
- **Read scopes can ask the provider for news.** `POST /v1/payments/{id}/sync` and
  `POST /v1/refunds/{id}/sync` accept `payments:read`. They only bring PayMesh's copy in line
  with the provider (at most once per 10 seconds per payment), and never move money.
- **Wrong discount codes are budgeted per client and per account.** A client address gets 10 wrong
  codes, then one a minute; the whole account 300, then one per 10 seconds (per instance). Guesses from
  many addresses can spend the account's budget, and then codes, valid ones too, wait until it refills;
  orders without a code still work.
- **Limits kept in memory are per instance.** Event streams (5 per key or user, 20 per account), refused
  credentials (30 a minute per address: an address over it is refused even with a valid key, unless that key was accepted in the last 15 minutes) and, with
  the memory store, the other rate limits multiply with the number of instances. Clients behind a proxy
  that `PAYMESH_TRUSTED_PROXIES` does not name share one address.
- **Requested exports:** at most 3 queued or running per environment, each over at most 366 days. Export
  files do not count toward the file storage quota; they expire after 7 days.
- **Mandates take one debit per frequency period**, counted by each debit's date (a scheduled debit's later
  date; India time for INR mandates, UTC otherwise). A late retry of a debit that slips into the next calendar
  period waits until that period's own debit has failed or the period after. Subscription debits are not held
  to it: their schedule keeps one per period, and a closing or catch-up charge may share a period.
- **A transfer whose outcome stayed unknown** keeps counting toward its payment's amount until it is resolved,
  so a new transfer of the same money is refused meanwhile.
- **A customer who cancels while a payment is being retried** (`past_due`) does not pay that period: the retry
  is voided. They could end the mandate at their bank with the same effect. Ask for it with a payment link.
- **Credit refunds stop at the first error** other than a payment that cannot be refunded; the answer lists the
  refunds made and `refundable_credit` what is left. A connection without partial refunds cannot refund part of
  a payment.
- **A dispute in another currency than its charge** blocks refunds of the whole charge until it is won.
- **Reconciliation files never resolve items by themselves.** A file run asks the provider for the status
  of each mismatch and leaves the item open; resolve it by hand where the provider cannot be asked.
- **Without `PAYMESH_SECRET_PEPPER` (development only)** page tokens, invoice, receipt and mandate links and
  simulator pages stop working when the process restarts, and separate api and worker processes do not
  accept each other's. Development mode without a pepper listens only on a loopback address.
- **Wrapped data keys share one fixed authenticated-data label.** A wrapped key moved to another row by
  someone with database write access only makes decryption fail, since every value's own label binds the
  tenant, object, field and key version. Binding purpose and owner into the wrap needs a release that reads
  both forms before one that writes the new one (rollback safety).
- **A suspended account still debits approved mandates.** Suspension stops API keys,
  sessions, new payments and mandate set-ups; debits of mandates customers approved earlier
  continue, and customers can still open their portal and cancel.
- **[Customer portal](../guides/customer-portal.md) links lead to longer-lived pages.** Expiring or revoking a
  portal does not end the subscription, receipt and invoice page links it showed. The customer cannot add a
  payment method there.
- **[Customer data exports](../guides/customer-data.md) leave some records out:** dispute evidence, payment links'
  `customer_notify` contacts, payments made without the customer's id, request-log IP addresses, blocklist
  entries, webhook events and deliveries, stored idempotent responses, provider webhooks received and the audit
  log. Search those yourself for an access request. The export file holds the customer's data in clear (encrypted
  at rest) until it expires after 7 days, also if the customer is erased meanwhile. One record that cannot be
  decrypted fails the whole export.
- **Customer messages.** The text and full phone number of a message stay encrypted until it is delivered or given
  up (about a day); the record, with the number masked, is kept 90 days. Messages are in English, and plain text
  only. Consent and the TRAI/DLT and WhatsApp template rules are the merchant's.
- **Customer retention counts from the last change.** Editing a customer or a payment starts the
  period again. Free text (`description`, `metadata`) is not searched for personal data.
- **Client secrets in checkout links.** A hosted page moves the secret from its link to a cookie,
  so a copied page address does not open in another browser ("Open in Chrome" from an in-app
  browser): the customer opens the original link again. Browsers without cookies keep the secret
  in the address. App and shipped proxy logs drop it.
- **Abuse detection.** Refund bursts are judged against the last 28 days, so a monthly refund run
  can be reported, and a tenant without refund history is judged by count only. Refunds made in a
  provider's own dashboard are not judged. Asking for another tenant's object answers `404` and is
  not recorded as a refused access. Budgets for `access.denied` events are per API process.

## Sandbox

- **UPI collect and QR test payments have no simulator link.** The hosted checkout page links to
  the sandbox simulator for UPI intent payments only (redirect methods reach it through
  **Continue**). Complete collect and QR test payments with a magic VPA such as
  `success@sandbox`, or a scenario `customer` step.
- **Older sandbox connections keep strong idempotency.** Only connections created by
  `paymesh sandbox start` in this release or later have the weak idempotency of most providers.
- **`emulate` covers five provider families.** `razorpay-like`, `cashfree-like`, `stripe-like`,
  `adyen-like` and `payu-like` (no `phonepe-like`). Mandates always use the sandbox vocabulary;
  dispute webhooks keep the sandbox shape except for stripe-like and adyen-like, and dispute
  observations carry no raw status.

## Licensing

- **No Enterprise licence can be verified yet.** `ee/licensing/trusted_keys.txt` is empty until
  the release signing public key is added; Enterprise features stay off.

## SDKs

- **The packages are not published yet.** Install the SDKs from a checkout of this repository.
- **`doc_url` links in errors do not resolve yet.** Use the
  [error reference](../reference/errors/) instead.
- **PHP SDK timeouts need Guzzle 7 or a timeout-aware client.** The 10 s read and 30 s write
  timeouts (and the per-request override) apply when the HTTP client is Guzzle 7 (used by default
  when installed, or a Guzzle client you pass) or implements
  `PayMesh\HttpClient\TimeoutAwareClientInterface`. PSR-18 has no timeout API, so any other
  PSR-18 client keeps its own timeouts.

## Not yet validated for this release

- The PHP and Java SDKs were tested on PHP 8.5 and JDK 21 only. The documented minimums (PHP 8.1,
  Java 11) were not run. Java code is compiled with `--release 11`; PHP 8.1 compatibility was
  reviewed by hand. The PHP SDK's tests for payment link changes, payment in parts, chosen amounts and revenue
  metrics were written but have not run yet (`cd sdks/php && composer install && vendor/bin/phpunit`); the Java
  SDK's run with `sh scripts/test-java-sdk.sh`, which needs no Maven.
- Helm chart, Docker Compose stack and goreleaser configuration (not executed end to end).
- The k6 scripts were not run. The same profiles were run with `tools/loadtest` on one machine
  ([performance](performance.md)); there are no results for separate servers.
- An external penetration test: a release-evidence item supplied outside the repository.
- TST-OPS-001 (`scripts/first-payment.sh`: Docker Compose up to a first sandbox payment in
  under 10 minutes) needs Docker. It runs in the nightly workflow, not in the local evidence run.
