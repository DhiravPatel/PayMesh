# ADR 0006: JSON over HTTP for out-of-process adapter plugins

- Status: Accepted
- Date: 2026-12-09
- Spec: 05 §5.6 (out-of-process plugins: "gRPC over a Unix domain socket … or mTLS TCP", contract in
  `plugin/proto/paymesh/adapter/v2/adapter.proto`), 09 threat "malicious community plugin"

## Context

Spec 05 §5.6 lets an adapter run outside the PayMesh process: written in another language, maintained by a
community, or kept out of the binary by the merchant. It names gRPC as the transport.

gRPC needs `google.golang.org/grpc` and protobuf code generation in PayMesh, and a gRPC toolchain in every
plugin's language. PayMesh adds no dependency without a clear need (the module has three direct ones), and the plugin
protocol carries one request and one answer per call: it uses none of gRPC's streaming. The goal of the
section is "plugins in any language"; the lower the bar for a plugin author, the better.

## Decision

- The protocol is HTTP/1.1 with JSON bodies: `POST /paymesh.adapter.v2/<Method>`, one method per contract method
  (the names of the spec's `service Adapter`, plus the methods contract 2.1–2.9 added). Transports are those of
  the spec: a Unix domain socket (mode 0600) or TCP with mutual TLS 1.3. A bearer token authenticates every
  request on both.
- The JSON is generated from the Go types of `adapters/sdk` by one reflection-based codec
  (`adapters/plugin/wire.go`): snake_case names, zero values left out, RFC 3339 times, durations in
  milliseconds, bytes in base64. `docs/reference/plugin-wire-types.md` is generated from the same code and a test
  fails when it is stale; it replaces the `.proto` file as the contract. A round-trip test fills every field of
  every protocol type and requires it to come back unchanged.
- Errors keep the fields of the spec's `AdapterError` message (`class`, `reached_provider`, `retryable_same_op`,
  `retry_after_ms`, `provider_http_status`, `provider_code`, `message`), plus `not_processed` and `webhook`, which
  the contract gained later.
- Everything else of §5.6 is built as specified: handshake (`GetInfo`, contract check, manifest hash), a health
  check every 10 s, credentials per call and only those of the manifest, crash during a call =
  `ErrTimeout`/`ReachedProvider: Maybe`, no Go `plugin` package. The egress restriction is enforced by an egress
  proxy in the core for plugins it launches (CONNECT to manifest hosts only), next to network policy.
- Signed plugins use Ed25519 signatures over the file's SHA-256 (`paymesh plugin keygen|sign`), with the trusted
  keys in the plugins file, instead of Sigstore/cosign (another dependency and an online transparency log). They
  are available in every edition: a supply-chain control should not depend on the licence.

## Consequences

- A plugin needs only an HTTP server and a JSON library: `adapters/plugin/examples/demopay` is a complete one in
  Python with its standard library only. Go adapters become plugins with `adapterplugin.Serve`.
- JSON is larger and slower to parse than protobuf. A provider call takes 100 ms or more; encoding and decoding a
  payment request and its answer with every field filled takes about 0.3 ms (`go test -bench Wire ./adapters/plugin`).
- There is no schema compiler: type errors in a plugin show up at run time. `paymesh plugin check` exercises the
  handshake and capabilities, and the generated reference lists every field.
- Adding a gRPC transport later remains possible: the method set and messages map one to one.
