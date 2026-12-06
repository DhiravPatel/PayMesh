# Fixtures

Recorded provider responses and webhook deliveries used by the offline conformance suite
(`paymesh adapter test --suite offline`). Tests load them with `os.ReadFile("fixtures/...")`
and serve them from `testkit.NewProviderServer`, so the adapter is exercised against real
provider bytes without any network access.

## What to record

- One response per documented payment status and refund status (CNF-STS, CNF-RFD).
- One failed payment per documented error code in `errorMap` (CNF-ERR-01).
- Every subscribed webhook event, with its headers (CNF-WHK-07).
- Error envelopes for 400, 401, 404, 409, 429 and 5xx responses (CNF-RCH).

## Naming

`<object>_<status-or-code>.json`, for example `payment_paid.json`, `payment_failed_insufficient_funds.json`,
`refund_processed.json`, `webhook_payment_updated.json`. Keep one object per file.

## Recording

1. Use the provider's **test** environment only, with a test account
   (`paymesh adapter test --suite full --live-test-account`, see `live_test.go`).
2. Scrub before committing: credentials, signatures, customer names, emails, phone numbers,
   VPAs, card numbers (even test PANs trip the PAN scanner) and IP addresses. Replace them with
   obviously fake values; the redaction tests (`AssertNoSecrets`) fail on Luhn-valid numbers.
3. Add a first line to the file's entry in RESEARCH.md: the date recorded and the API version.
   A capability may be declared only against a passing test or a **dated** fixture (REQ-ADP-001).
4. Webhook fixtures: store the raw body exactly as received (signatures cover the bytes) and
   re-sign it in the test with the test secret; never commit the real webhook secret.

`payment_paid.json` is a synthetic example of the shape `TestFixturePaymentPaid` expects.

TEMPLATE: replace the synthetic example with recorded fixtures.
