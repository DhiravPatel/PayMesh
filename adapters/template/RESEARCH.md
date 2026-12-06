# Template Pay: provider research record

Mandatory for every adapter (spec 11 §11.1, 05 §5.8 step 2). Fill it from the provider's
**official** documentation before writing code, and keep it current: it is reviewed with every
change to the mapping tables.

Rules:

- Cite the documentation URL for every fact, and the date you read it.
- Mark each fact **[Verified YYYY-MM]** once a test-account call or a recorded fixture confirms
  it, and **[Unverified]** until then. Capabilities backed only by [Unverified] facts stay
  `experimental` (REQ-ADP-001).
- When the docs contradict each other, record both readings and the choice the code makes.
- Never paste credentials, real customer data or full card numbers here.

TEMPLATE: replace every "TODO" cell below, then delete this line.

| Item | Record |
|---|---|
| Official docs URL(s) and review date | TODO |
| API version(s) pinned | TODO (also `provider_api_version` in manifest.yaml) |
| Authentication scheme | TODO (header names, key types, request signing) |
| Test environment and how to get access | TODO (sandbox host, sign-up steps, test credentials) |
| Merchant eligibility (countries, business types) | TODO |
| Methods and flows available to the merchant's account | TODO (Capabilities.Methods) |
| Create-payment model (order → payment, intent, session, form post) | TODO |
| Merchant reference field, max length, charset, uniqueness | TODO (`referenceMaxLen`, `referenceCharset`) |
| Idempotency mechanism and validity window | TODO (strong / weak / none; header name; key length; window) |
| Status inquiry by merchant reference? by provider ID? visibility delay? | TODO (StatusCaps) |
| Status vocabulary (every status) → normalized mapping | TODO (`documentedPaymentStatuses`, `paymentStatusMap`) |
| Error codes → normalized mapping | TODO (`documentedErrorCodes`, `errorMap`) |
| Webhook events, signature scheme, retry policy, event ID, ordering | TODO (webhooks.go, replay window, secret rotation) |
| Refund API, partial/multiple, instant, window, status inquiry | TODO (RefundCaps, `refundStatusMap`) |
| Capture/void semantics, authorization validity | TODO (declare only with Capturer/Voider) |
| Mandates/recurring APIs | TODO |
| Settlement and transaction report APIs/files | TODO |
| Rate limits | TODO (manifest.yaml `rate_limits`) |
| Amount format and currency exponent handling | TODO (decimal string or minor units; `formatAmount`) |
| Known edge cases | TODO (late success, duplicate captures, partial outages) |
| Terms restricting third-party platforms | TODO |

## Status mapping evidence

One row per documented status, with the docs reference and the fixture that proves it.

| Provider status | Normalized state | Source | Fixture |
|---|---|---|---|
| TODO | | | |

## Error mapping evidence

| Provider code | Meaning (docs wording) | Normalized code | Fixture |
|---|---|---|---|
| TODO | | | |

## Open questions

- TODO
