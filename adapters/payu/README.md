# PayU India adapter (`payu`)

Maturity: **experimental**. No PayU test account was used to build or verify this adapter; all
fixtures in the tests are synthetic, shaped after the documented responses. Per REQ-ADP-001/003
nothing here may be promoted until a conformance report against a PayU test account exists.

Status markers: **[Verified 2026-12]** = checked against official PayU docs on 2026-12-04
(URL given); **[Unverified]** = from the PayMesh spec or prior knowledge, must be confirmed
against current docs and a test account.

## Provider research record (spec 11.1)

| Item | Record |
|---|---|
| Official docs URL(s) and review date | Reviewed 2026-12-04: https://docs.payu.in/docs/generate-hash-merchant-hosted, https://docs.payu.in/reference/verify_payment_api, https://docs.payu.in/reference/payment-state-explanations, https://docs.payu.in/reference/refund_transaction_api, https://docs.payu.in/reference/check_action_status_api_with_request_id, https://docs.payu.in/reference/check_action_status_api_with_payu_id (search summary only), https://docs.payu.in/docs/cb-integration-non-seamless, https://docs.payu.in/reference/error-codes, https://docs.payu.in/reference/issuer-decline-error-codes (search summary only) |
| API version(s) pinned | Classic `_payment` hosted checkout (v1) + `merchant/postservice.php?form=2` commands. PayU's v2 APIs (e.g. `txnId` ≤ 50) are not used. |
| Authentication scheme | Merchant key (public) + salt (secret). Payment request hash `sha512(key\|txnid\|amount\|productinfo\|firstname\|email\|udf1\|udf2\|udf3\|udf4\|udf5\|\|\|\|\|\|SALT)` [Verified 2026-12; the page also shows a newer v19 field order with udf6–10, user_token, offer_key, ... which this adapter does not use]. Postservice hash `sha512(key\|command\|var1\|salt)` [Verified 2026-12]. One search result claims the PayU-ID variant of check_action_status hashes twice [Unverified; adapter hashes once]. |
| Test environment | `https://test.payu.in/_payment` and `https://test.payu.in/merchant/postservice.php?form=2` [Verified 2026-12]. Test credentials from the PayU dashboard [Unverified]. |
| Live endpoints | Postservice `https://info.payu.in/merchant/postservice.php?form=2` [Verified 2026-12]; payment page `https://secure.payu.in/_payment` [Unverified]. Egress allowlist contains only the postservice hosts (`test.payu.in`, `info.payu.in`); the payment page is reached by the customer's browser. |
| Merchant eligibility | Indian merchants [Unverified]. Adapter declares INR / IN only. |
| Methods and flows | Hosted page: UPI (intent/QR; collect only with setting `upi_collect=true`), cards, net banking, wallets, EMI [Unverified per account]. `enforce_paymethod` values sent: upi → `upi`, card → `creditcard\|debitcard`, netbanking → `netbanking`, wallet → `cashcard`, emi → `emi` [Unverified]. S2S/seamless flows are not implemented. |
| Create-payment model | Browser form POST to the hosted page: `next_action.redirect` with `method: POST` and `form_fields` {key, txnid, amount, productinfo, firstname, email, phone, surl, furl, udf1–udf5, enforce_paymethod, hash}. surl = furl = PayMesh ReturnURL (PayU POSTs the response there). The salt is never in the form; the hash is a digest. `|` and control characters are stripped from every hashed field so customer data cannot shift the hash chain. Mandatory fields per the cross-border page also include lastname/zipcode/udf4/udf5 [Verified 2026-12 for cross-border only; not sent, Unverified for domestic]. |
| Merchant reference field | `txnid`, ≤ 25 chars, varchar, must not have succeeded before [Verified 2026-12, cb-integration-non-seamless]. PayMesh references are 30 chars (`att_`/`rfd_` + 26-char ULID), so the adapter **compacts** them reversibly: marker `A`/`R` + the 128-bit ULID in 22 base62 digits = 23 chars (fits txnid and the 23-char refund token). Short `[A-Za-z0-9_-]` references pass through unchanged; a short reference that would decode as a compact value is rejected (keeps the mapping injective). The full reference is also sent in `udf1` (covered by both hashes, returned in callbacks). Declared `ProviderReferenceMaxLen: 30` with charset `^([A-Za-z0-9_-]{1,25}\|(att\|rfd)_[0-9A-HJKMNP-TV-Z]{26})$`. |
| Idempotency | No idempotency key. A txnid that already succeeded is rejected → **weak**. With `preflight_verify=true` (default) CreatePayment first runs `verify_payment`; if the txnid already has a transaction at PayU, that state is returned instead of a new form. Refunds: token unique per refund; "token already used or request pending" → mapped to `ReachMaybe`, not definitive → **weak** [message Verified 2026-12]. |
| Status inquiry | `verify_payment` with var1 = txnid (pipe-separated multiples allowed) → `{status, msg, transaction_details{txnid:{mihpayid, status, unmappedstatus, amt, transaction_amount, error_code, error_Message, field9, bank_ref_num, mode, bankcode, addedon}}}`; unknown txnid → `mihpayid`/`status` = "Not Found" [Verified 2026-12]. By provider ID: not implemented (`ByProviderID: false`). Visibility delay unknown; declared 60 s [Unverified]. Docs' field table says `mihpayupid`, samples say `mihpayid` — both are read. |
| Status vocabulary | unmappedstatus [Verified 2026-12]: `captured`→succeeded; `auth`→processing (authorized, not captured; PayU capture not implemented); `userCancelled`, `bounced`→failed (`cancelled`); `dropped`→failed (`processing_error`); `failed`→failed (error_code mapping); `autoRefund`→failed (`processing_error`; PayU refunded a transaction found successful during reconciliation — surfaced as failed, not as a provider-origin refund); `initiated`→requires_action; `in progress`, `pending`→processing. Fallback on mapped status: success/failure/pending. Undocumented → unknown. |
| Error codes → normalized mapping | `E000` = no error. `E308` (Transaction Failed at bank end) → processing_error; `E500` (Bank failed to authenticate the customer) → authentication_failed; `E706` (INSUFFICIENT_FUNDS, issuer response 51) → insufficient_funds; `E756` (tokenization failed / BIN unsupported) → card_declined [Verified 2026-12 via PayU error-code pages]. The full code tables are loaded dynamically on the docs site and could not be reviewed; every other code maps to `unknown` (REQ-ERR-002) until fixtures from a test account exist. |
| Webhook events, signature, retry, event ID, ordering | Payment success/failure webhooks/callbacks (form-encoded; JSON object also accepted). Reverse hash `sha512([additional_charges\|]SALT\|status\|\|\|\|\|\|udf5\|udf4\|udf3\|udf2\|udf1\|email\|firstname\|productinfo\|amount\|txnid\|key)` [Verified 2026-12], compared in constant time (case-insensitive hex); the `key` field must equal the connection's merchant key. No event ID, no timestamp → no replay window; dedupe key = SHA-256 of the verified reverse hash, i.e. of the signed fields only (a replay with an edited `mihpayid` is a duplicate). **Limitation:** fields outside the hash chain (`mihpayid`, `mode`, `bank_ref_num`, `error`, `unmappedstatus`, ...) are not authenticated by PayU's scheme; the adapter therefore uses `unmappedstatus` only when it agrees with the authenticated `status` (e.g. `captured` only with `success`), so the normalized state cannot be forged; failure codes can, and the core's rule "inquiry beats webhook" (07 §7.1.2) applies. Provider IDs (`mihpayid`, `bank_ref_num`) are therefore never taken from a callback (the payer's browser posts the full set to surl/furl): the core learns them by `verify_payment` after a callback success, and CreateRefund resolves an unknown `mihpayid` the same way [scheme limitation; Unverified whether PayU signs more fields in newer webhook versions]. Refund webhooks are **not supported** (cannot be authenticated with the documented payment reverse hash); they fail verification and refunds resolve by status inquiry. Retry policy and event names [Unverified]. |
| Refund API | `cancel_refund_transaction`: var1 = mihpayid, var2 = token (unique, ≤ 23), var3 = amount; response `{status:1, msg:"Refund Request Queued", request_id, bank_ref_num, mihpayid}` (auth cancellation returns `txn_update_id`); status-0 messages "token is empty", "amount is empty", "transaction not exists", "Refund request failed", "token already used or request pending", "Cancel request failed"; `error_code` 102 = success [Verified 2026-12]. var3's type is inconsistent in the docs (integer schema, decimal samples); the adapter sends a decimal string [Unverified]. Partial and multiple refunds; refund of a pre-auth must be full [Verified 2026-12]. No instant flag declared. Window unknown. |
| Refund status | `check_action_status` with var1 = request_id; or var1 = mihpayid, var2 = `payuid` for all refunds of a payment (adapter matches by token) [Verified 2026-12 summary]. The docs disagree on the command name (`check_action_status` vs `check_action_status_txnid`); the adapter uses `check_action_status` [Unverified]. Status values differ between pages (QUEUED, SUCCESS, FAILURE, IN PROGRESS, REQUESTED, od_hit vs pending, success, failed, processing) — the table maps the union, case-insensitively. |
| Capture/void | Not implemented (`auth` reported as processing). |
| Mandates/recurring | Not implemented. |
| Settlement and transaction report APIs | Not implemented. |
| Rate limits | Not published [Unverified]; manifest declares conservative token buckets. |
| Amount format | Decimal rupees string via `sdk.FormatDecimal` (e.g. `2500.00`); responses parsed with `sdk.ParseDecimal`, numbers decoded as literal text (never floats). |
| Known edge cases | Hosted page allows retries within one txnid; `verify_payment` returns the latest state. "Capture is done today, please check for refund status tomorrow" returns status 1 possibly without request_id → refund reported processing; GetRefund then finds it by token. |
| Terms restricting third-party platforms | Not reviewed [Unverified]. |

## Capabilities declared

Methods (all `experimental`): upi (intent, qr; collect only with `upi_collect=true`), card
(hosted), netbanking (redirect), wallet (redirect), emi (card, cardless). INR / IN. Refunds
(partial, multiple, status inquiry). Webhooks `sha512-reverse-hash-chain` (no event ID, no
timestamp). Idempotency weak/weak. Status by reference only. 3DS/AFA runs on the hosted page on its
own; ThreeDS is not declared because `_payment` has no per-payment "request 3DS" field to honour
`RequestThreeDS` (contract 2.1).

Optional interfaces: `HealthProber` only. Not implemented: `Capturer`, `Voider`, `Canceller`,
`MandateProvider`, `SettlementReporter`, `TransactionLister`, `DisputeProvider`.

## Settings

`preflight_verify` (default `true`), `default_productinfo`, `default_firstname`,
`default_email` (PayU requires an email; without one CreatePayment fails with a definitive
bad-request error), `default_phone`, `upi_collect`.
