# Known limitations

This page lists what the current release does not do, or does not yet prove, so operators can
decide before going live. It is part of the release evidence bundle (spec 17 §17.2) and is
updated with every release.

## Payment providers

- **Real-provider adapters are `experimental`.** Stripe, Adyen, Razorpay, Cashfree, PayU and
  PhonePe pass the offline conformance suite against recorded fixtures. None has passed the
  suite against a provider test account, so every capability except the sandbox's is "declared,
  not verified" in the [capability matrix](release-evidence.md). Do not use them for live
  payments before a passing `paymesh adapter test --suite full --live-test-account` report.
- **3-D Secure re-attempts only where the connection can request 3DS.** After an
  `authentication_required` soft decline, PayMesh re-attempts once with 3DS on Stripe, Adyen and
  sandbox connections. The India adapters cannot request it per payment (their hosted pages
  always authenticate), so there the decline stays final. Saved-card payments and mandate
  executions are never re-attempted.
- **Provider-reported duplicate payments are flagged, not refunded.** When a provider reports a
  second payment for one PayMesh attempt, the payment gets `duplicate_detected` and
  `payment.duplicate_detected` is sent; refund the duplicate in the provider dashboard.
- **Dispute acceptance and dispute listing** are recorded in PayMesh only: no adapter exposes a
  provider operation for them.
- **No out-of-process adapter plugins** beyond the documented protocol have been exercised
  against a third-party plugin.

## Operations

- **Rate limits are per process.** With several API replicas, the effective limit is the
  configured limit times the number of replicas.
- **Restores are single-process.** `paymesh backup restore` streams the decrypted archive into
  one `pg_restore` (no `-j`, which needs a seekable plaintext file). For large databases, use WAL
  archiving / point-in-time recovery as the primary restore path.
- **Backups are encrypted under the deployment KEK only.** There is no separate offline backup
  key: keep every retired master key for as long as backups wrapped by it are retained.
  `--old-master-key-file` accepts a local master key file; a backup wrapped by a different Vault
  Transit key needs that key configured as the KEK.
- **Auto-disabled webhook endpoints are announced in the dashboard, not by e-mail.** PayMesh has
  no e-mail sender. When an endpoint is disabled after 72 hours of failures, the dashboard home
  shows a warning to every user of the account, and the endpoint page shows the reason and a
  Re-enable action. For out-of-band alerts, alert on the warning log line
  `webhook endpoint disabled automatically` (fields `tenant_id`, `endpoint_id`, `reason`).
- **Tracing exports OTLP over HTTP with JSON only.** gRPC and protobuf are not supported. Webhook
  delivery spans are parented on the event's trace rather than linked; job spans start new
  traces; no trace headers are sent to providers or merchant endpoints.
- **Offline adapter tests block network access through proxy settings only.** A test that opens
  raw sockets is not stopped by `paymesh adapter test --suite offline`.

## Sandbox

- **The hosted simulator's buttons are refused by Chromium-based browsers.** PayMesh sends
  `Referrer-Policy: no-referrer`, so Chromium posts the simulator form with `Origin: null`, and
  the simulator's same-origin check rejects that with 403. Approve, decline or abandon test
  payments with a magic value (for example VPA `success@sandbox`) or a scenario `provider` step
  instead. The dashboard end-to-end test for the simulator is marked as an expected failure until
  this is fixed.
- **`emulate` covers five provider families.** `razorpay-like`, `cashfree-like`, `stripe-like`,
  `adyen-like` and `payu-like` (no `phonepe-like`). Mandates always use the sandbox vocabulary;
  dispute webhooks keep the sandbox shape except for stripe-like and adyen-like, and dispute
  observations carry no raw status.

## Licensing

- **No Enterprise licence can be verified yet.** `ee/licensing/trusted_keys.txt` is empty until
  the release signing public key is added; Enterprise features stay off.

## Not yet validated for this release

- PHP and Java SDK test suites (their toolchains were not available in the release
  environment).
- Helm chart, Docker Compose stack and goreleaser configuration (not executed end to end).
- Published load-test numbers (12 §12.6), including the k6 webhook-storm script, and an external
  penetration test: release-evidence items supplied outside the repository.
- TST-OPS-001 (`scripts/first-payment.sh`: Docker Compose up to a first sandbox payment in
  under 10 minutes) needs Docker. It runs in the nightly workflow, not in the local evidence run.
