# Plugin protocol

An out-of-process adapter plugin is a program that implements the [adapter contract](../../adapters/sdk/contract.go)
(spec 05) and answers PayMesh over HTTP/1.1 with JSON bodies. This page is the protocol; the
[plugins guide](../guides/plugins.md) explains how to run one. Every object is listed field by field in
[plugin wire types](plugin-wire-types.md).

Protocol version: **2** (adapter contract 2.x; the plugin's manifest names the minor it was built against).

> The spec (05 §5.6) names gRPC. PayMesh uses JSON over HTTP instead ([ADR 0006](../adr/0006-plugin-protocol-json.md)): it needs no
> code generation, every language serves it from its standard library, and each method still maps one to one to
> the contract.

## Transport

| | Launched plugin | Sidecar on a socket | Sidecar over TCP |
|---|---|---|---|
| Who starts it | PayMesh | you | you |
| Where it listens | the Unix socket in `PAYMESH_PLUGIN_SOCKET` (mode 0600) | a Unix socket you choose | `host:port`, TLS 1.3 with a client certificate (mutual TLS) |
| Token | `PAYMESH_PLUGIN_TOKEN` | the content of `token_file` | the content of `token_file` |

Every request is `POST /paymesh.adapter.v2/<Method>` with these headers:

| Header | Value |
|---|---|
| `Authorization` | `Bearer <token>` (compare in constant time; answer `401` to anything else) |
| `PayMesh-Plugin-Protocol` | `2` (answer `400` to another value) |
| `Content-Type` | `application/json` |

A request or answer may hold at most 40 MiB and at most 200,000 JSON values (objects, arrays and scalars);
PayMesh refuses larger ones. Page your lists (a few hundred items) well below it.

Answer every method with **HTTP 200** and a `Result` object, also when the adapter failed. Use another status
only when you did not run the adapter: `401` (token), `400` (protocol version or a body you cannot read), `404`
(unknown method), `413` (body over 40 MiB). PayMesh treats those as **not sent**; any other status, a broken
connection or an unreadable 200 as **maybe sent**, so the payment waits for a status inquiry.

## Encoding

- Field names are snake_case (`provider_payment_id`), as listed in [plugin wire types](plugin-wire-types.md).
- Leave out zero values; a missing field is its zero value (`""`, `0`, `false`, no time, no object). An object
  that is present but empty (`"mandates": {}`) is not the same as a missing one.
- Times are RFC 3339 strings in UTC (`2027-01-02T03:04:05.123Z`). Durations are integers of milliseconds, and their
  names end in `_ms` (`retry_after_ms`). Byte strings (webhook bodies, evidence files) are base64.
- Ignore fields you do not know: PayMesh may send fields of a newer contract minor.
- An integer without `_ms` keeps the unit of its Go field (for example `await_otp.resend_after` is seconds,
  amounts are minor units).

## Envelopes

A request for a connection is a `Call`:

```json
{
  "connection": {
    "id": "conn_01H…", "tenant_id": "ten_01H…", "environment": "test",
    "settings": {"base_url": "https://sandbox.acme.example"},
    "notify_url": "https://pay.example.com/hooks/acmepay/conn_01H…",
    "credentials": {"key_id": "…", "key_secret": "…"},
    "now": "2027-01-02T03:04:05Z"
  },
  "request": { "operation_id": "op_…", "amount": {"amount": 49900, "currency": "INR"}, "…": "…" },
  "deadline": "2027-01-02T03:04:15Z"
}
```

- `credentials` holds only the credentials your manifest declares, decrypted for this call. **Never store, log or
  cache them**; use them for this request and drop them.
- `now` is PayMesh's clock for the connection (the sandbox clock can run ahead): count time from it.
- `deadline` is when PayMesh stops waiting. Give up on the provider before it.

An answer is a `Result`, with either `result` or `error`:

```json
{"result": {"state": "requires_action", "provider_order_id": "ord_9", "next_action": {"type": "redirect", "redirect": {"url": "https://…", "method": "GET"}}}}
```

```json
{"error": {"class": "timeout", "reached_provider": "maybe", "message": "no answer from the provider in 10 s"}}
```

A decline is not an error: it is a `result` with `"state": "failed"` and a `failure`.

## Errors

| Field | Meaning |
|---|---|
| `class` | `timeout`, `connect`, `rate_limited`, `provider_unavailable`, `authentication`, `bad_request`, `not_found`, `protocol`, `unsupported`, `canceled` |
| `reached_provider` | `no`, `yes` or `maybe`. **Say `no` only when you are sure the provider never saw the request**: a wrong `no` can charge a customer twice. Anything else is taken as `maybe`. |
| `not_processed` | the provider documents that it did not act on the request (400 validation, 401, 429) |
| `retryable_same_op` | resending the same operation with the same idempotency key is safe |
| `retry_after_ms` | the provider's Retry-After |
| `provider_http_status`, `provider_code` | what the provider answered |
| `message` | for logs; no secrets, no card numbers, no personal data |
| `webhook` | for `VerifyWebhook`: `invalid_signature`, `replay_window` or `missing_secret`. Send it with `class: protocol` and `reached_provider: no`: PayMesh answers the provider accordingly and, for `invalid_signature`, retries with the previous webhook secret during a rotation |
| `plain` | set by Go plugins when the adapter returned an error that is not an `AdapterError`; PayMesh then treats it as an unclassified error (reach `maybe`). Other plugins leave it out |

## Methods

| Method | `request` | `result` | Contract |
|---|---|---|---|
| `GetInfo` | none (`{}` body) | [`GetInfoResponse`](plugin-wire-types.md#getinforesponse) | handshake |
| `Health` | none (`{}` body) | `{}` | health check |
| `GetCapabilities` | none | [`Capabilities`](plugin-wire-types.md#capabilities) | `Capabilities` |
| `ValidateCredentials` | none | `{}` | `ValidateCredentials` |
| `CreatePayment` | [`CreatePaymentRequest`](plugin-wire-types.md#createpaymentrequest) | [`PaymentObservation`](plugin-wire-types.md#paymentobservation) | `CreatePayment` |
| `GetPayment` | [`PaymentRef`](plugin-wire-types.md#paymentref) | `PaymentObservation` | `GetPayment` |
| `CreateRefund` | [`CreateRefundRequest`](plugin-wire-types.md#createrefundrequest) | [`RefundObservation`](plugin-wire-types.md#refundobservation) | `CreateRefund` |
| `GetRefund` | [`RefundRef`](plugin-wire-types.md#refundref) | `RefundObservation` | `GetRefund` |
| `VerifyWebhook` | [`WebhookInput`](plugin-wire-types.md#webhookinput) | [`VerifiedWebhook`](plugin-wire-types.md#verifiedwebhook) | `VerifyWebhook` |
| `ParseWebhook` | `VerifiedWebhook` | [`Observations`](plugin-wire-types.md#observations) | `ParseWebhook` |
| `Capture` | [`CaptureRequest`](plugin-wire-types.md#capturerequest) | `PaymentObservation` | `Capturer` |
| `Void` | [`VoidRequest`](plugin-wire-types.md#voidrequest) | `PaymentObservation` | `Voider` |
| `CancelPending` | `PaymentRef` | `PaymentObservation` | `Canceller` |
| `CreateMandate`, `ExecuteMandate` | [`CreateMandateRequest`](plugin-wire-types.md#createmandaterequest), [`ExecuteMandateRequest`](plugin-wire-types.md#executemandaterequest) | [`MandateObservation`](plugin-wire-types.md#mandateobservation), `PaymentObservation` | `MandateProvider` |
| `GetMandate`, `RevokeMandate` | [`MandateRef`](plugin-wire-types.md#mandateref) | `MandateObservation` | `MandateProvider` |
| `ListSettlements` | [`SettlementQuery`](plugin-wire-types.md#settlementquery) | [`SettlementPage`](plugin-wire-types.md#settlementpage) | `SettlementReporter` |
| `ListSettlementItems` | [`SettlementItemsRequest`](plugin-wire-types.md#settlementitemsrequest) | [`SettlementItemPage`](plugin-wire-types.md#settlementitempage) | `SettlementReporter` |
| `ListTransactions` | [`TxnQuery`](plugin-wire-types.md#txnquery) | [`TxnPage`](plugin-wire-types.md#txnpage) | `TransactionLister` |
| `GetDispute`, `AcceptDispute` | [`DisputeRef`](plugin-wire-types.md#disputeref) | [`DisputeObservation`](plugin-wire-types.md#disputeobservation) | `DisputeProvider`, `DisputeAccepter` |
| `SubmitEvidence` | [`EvidenceRequest`](plugin-wire-types.md#evidencerequest) | `DisputeObservation` | `DisputeProvider` |
| `ListDisputes` | [`DisputeQuery`](plugin-wire-types.md#disputequery) | [`DisputePage`](plugin-wire-types.md#disputepage) | `DisputeLister` |
| `DefenseReasons` | `DisputeRef` | [`DefenseReasonsResponse`](plugin-wire-types.md#defensereasonsresponse) | `DefenseReasoner` |
| `FetchReport` | [`FetchReportRequest`](plugin-wire-types.md#fetchreportrequest) | [`FetchReportResponse`](plugin-wire-types.md#fetchreportresponse) | `ReportFetcher` |
| `RemoveMethod` | [`SavedMethodRef`](plugin-wire-types.md#savedmethodref) | `{}` | `MethodRemover` |
| `Probe` | none | `{}` | `HealthProber` |

`GetInfo` and `Health` carry no connection: their body is `{}` and they need no credentials. `Health` answers
`{}` or `{"result": {}}` (both are an empty result).

### Handshake

`GetInfo` answers `{"result": {"manifest": "<manifest.yaml, verbatim>", "implements": ["Capturer", …]}}`.

- `manifest` is your adapter manifest (spec 05 §5.5) as text. PayMesh validates it, takes the adapter's code,
  version, contract minor and maturity from it, and keeps its SHA-256: a plugin that sends another manifest after
  a restart is not taken back until PayMesh restarts. Its `credentials` list says which credentials each call
  carries; its `egress_hosts` which hosts the egress proxy lets you reach.
- `implements` names the optional interfaces you implement: `Capturer`, `Voider`, `Canceller`, `MandateProvider`,
  `SettlementReporter`, `TransactionLister`, `DisputeProvider`, `DisputeAccepter`, `DisputeLister`, `MethodRemover`,
  `HealthProber`, `DefenseReasoner`, `ReportFetcher`. They must match the capabilities you declare (`manual_capture` needs `Capturer`, and so on), as
  for a built-in adapter. Answer every method you do not implement with `class: unsupported`, `reached_provider: no`, `not_processed: true`.

## Lifecycle of a launched plugin

1. PayMesh checks the file's SHA-256 and signature (see the guide), then starts the program in its own process
   group with **only** these environment variables: `PAYMESH_PLUGIN_SOCKET`, `PAYMESH_PLUGIN_TOKEN`,
   `PAYMESH_PLUGIN_LAUNCHED=1`, `HOME` and
   `TMPDIR` (a private directory), `PATH`, `LANG`, `LC_ALL`, `TZ`, the proxy variables below, and the `env` of
   the plugins file. Nothing of PayMesh's own configuration reaches it.
2. The plugin listens on the socket within `start_timeout` (10 s). PayMesh calls `GetInfo`.
3. PayMesh calls `Health` every 10 s. Three failures in a row, or the process ending, take the plugin down: calls
   then fail at once as not sent, routing moves payments to other connections, and PayMesh restarts the plugin
   after 1 s, 2 s, 4 s … up to 1 minute. The wait goes back to 1 s once the plugin has stayed up for a minute.
4. A call in flight when the plugin dies is a `timeout` that **may** have reached the provider: the attempt
   becomes `unknown` and PayMesh asks the provider (`GetPayment`) once the plugin is back.
5. To stop it, PayMesh sends SIGTERM to the process group and SIGKILL 5 s later. When the plugin's own process
   ends, whatever is left of its process group is killed, so processes it started do not outlive it.
6. PayMesh keeps the plugin's **stdin** open. When `PAYMESH_PLUGIN_LAUNCHED` is `1` and reading stdin returns
   end-of-file, PayMesh has died: exit. A sidecar you start yourself does not get the variable and should
   ignore stdin.

### Egress proxy

With `egress: proxy` (the default) `HTTPS_PROXY` and `HTTP_PROXY` point at PayMesh's egress proxy with a password
of this plugin. It tunnels (`CONNECT`) only to the hosts of your manifest's `egress_hosts`, on port 443, and
only when they resolve to public addresses (never loopback, private, link-local or metadata addresses); plain
HTTP is refused. Use an HTTP client that honours `HTTPS_PROXY` (Go's, Python's `urllib`, Node's with an agent),
and block the plugin's direct traffic at the network so that the proxy is its only way out. A test connection
pointed at a plain-HTTP mock on your machine cannot pass the proxy: use `egress: direct` for it.
