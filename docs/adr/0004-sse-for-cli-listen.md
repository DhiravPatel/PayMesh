# ADR 0004: Server-Sent Events for `paymesh listen`

- Status: Accepted
- Date: 2026-12-04
- Spec: 07 §7.3 ("opens an authenticated outbound connection (WebSocket)"), 13 §13.5, 13 §13.4;
  implementation notes §2.2 (`GET /v1/events/stream`)

## Context

`paymesh listen --forward-to http://localhost:3000/webhooks` lets developers receive PayMesh
events locally without a public tunnel. The CLI opens an outbound connection to the PayMesh
instance and relays each event to the local URL with the same signature headers. Spec 07 §7.3
names WebSocket for this connection.

The stream is one-directional (server to CLI). WebSocket would require a third-party library in
the server (Go's standard library has no WebSocket server), upgrade handling in every reverse
proxy (nginx `Upgrade`/`Connection` headers, ingress annotations), and its own keepalive logic.
checkout.js may also listen to server-sent events (13 §13.4).

## Decision

Use **Server-Sent Events** (`text/event-stream`) over plain HTTPS:

- Endpoint `GET /v1/events/stream`, authenticated like other merchant API calls (secret or
  restricted key with `events:read`, or a dashboard session). Optional filter `?types[]=payment.*`.
- Each SSE message: `id: evt_...`, `event: <event type>`, `data: <event JSON as rendered for the
  endpoint's API version>`. Comment heartbeats (`: ping`) every 15 s keep proxies from closing idle
  connections.
- Resume with the standard `Last-Event-ID` header; the server replays events after that ID from
  the events table (retention 30 days).
- The CLI signs the forwarded request locally with the same scheme as outbound webhooks
  (`PayMesh-Signature: v1=...`, `PayMesh-Timestamp`, `PayMesh-Event-Id`) using a CLI session
  secret it prints at start, so merchant verification code is exercised unchanged.
- Delivery semantics remain at-least-once; developers dedupe on event ID as in production.

## Consequences

- No extra dependency: `net/http` with `http.Flusher` on the server, a line reader in the CLI.
- Works through HTTP/1.1 and HTTP/2 proxies without upgrade handling. Proxies **must not buffer**
  the stream: `deploy/nginx/paymesh.conf` sets `proxy_buffering off`, long `proxy_read_timeout` and
  disables gzip for `/v1/events/stream`; the server also sends `X-Accel-Buffering: no` and
  `Cache-Control: no-cache`. Caddy flushes streaming responses (`flush_interval -1` in
  `deploy/caddy/Caddyfile`).
- Long-lived connections count against per-tenant connection limits; the server caps concurrent
  streams per API key.
- Bidirectional features (for example the CLI acknowledging deliveries) are not possible over SSE;
  acknowledgement is not needed for local development.

## Alternatives considered

| Alternative | Why not |
|---|---|
| WebSocket (spec 07 §7.3) | Extra library, proxy upgrade configuration, no benefit for a one-way stream |
| Long polling `GET /v1/events?created[gte]=` | Higher latency and request volume; still available as a fallback |
| gRPC streaming | Requires HTTP/2 end to end and a gRPC stack in the CLI path |

## Compliance with the specification

**Deviation from 07 §7.3**, which says WebSocket. The user-visible behaviour of `paymesh listen`
(authenticated outbound connection, relayed events with the same signatures, no tunnel) is
unchanged. Spec 07 §7.3 should be updated to "Server-Sent Events" when the specification is next
revised.
