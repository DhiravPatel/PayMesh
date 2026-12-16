# PayMesh

**Universal payment orchestration. One integration. Multiple payment providers. Complete control.**

PayMesh is a payment orchestration platform written in Go. You integrate the PayMesh API or an
SDK once, connect the payment provider accounts you already own (Razorpay, Cashfree, PayU, Stripe,
Adyen and others), and PayMesh routes, fails over, normalizes, refunds and reconciles payments
across them. Adding, removing or switching a provider is a configuration change, not a code change.

## What PayMesh is

- A unified REST API and a single signed webhook format for every provider.
- A routing engine: rule-based routing, weighted load balancing, cost-based ordering and
  health-aware circuit breakers, with a recorded explanation for every decision.
- **State-aware failover**: PayMesh moves a payment to another provider only when it is provably
  safe. A timeout after the provider may have accepted the request is an *unknown outcome* and is
  resolved by status inquiry, never by blindly retrying elsewhere
  (see [failover behaviour](docs/guides/failover-behaviour.md)).
- One payment state machine across providers, an idempotent operation journal, a refund engine
  with over-refund protection, and reconciliation against provider reports and settlements.
- A sandbox with a deterministic failure simulator (timeouts after acceptance, duplicate and
  out-of-order webhooks, late success, provider outages) that runs with no network access.
- A credential vault (envelope encryption, AES-256-GCM, key-encryption key kept outside the database).
- A single binary (`paymesh`) with PostgreSQL as the only required dependency.

## What PayMesh is not

PayMesh is a **technology service provider**: money moves through the merchant's own provider
accounts; PayMesh moves only data. **[Legal review]** — the regulatory boundary is described in
[docs/legal/regulatory-boundary.md](docs/legal/regulatory-boundary.md) and is not legal advice.

Non-goals:

- Acquiring, issuing, settlement, escrow, wallets or stored value.
- Becoming a UPI PSP, TPAP, payment aggregator or payment gateway.
- Storing PAN, CVV, PIN or track data in the Community Edition (card data stays in
  provider-hosted pages, fields or SDKs).
- Bypassing provider risk checks, 3DS, AFA or KYC.
- Treating a browser redirect, SMS or email as proof of payment.
- Machine-learning routing before there is enough clean data to evaluate it.
- Payouts/disbursements in v2.0.

PayMesh does not remove provider fees: provider processing fees (MDR and others) still apply and
are paid by the merchant directly to each provider.

## Editions

| Capability | Community (Apache-2.0) | Enterprise (self-hosted, licensed) | Cloud (hosted SaaS) |
|---|---|---|---|
| Unified API, SDKs, webhooks, all official adapters | Yes | Yes | Yes |
| State machine, idempotency, safe failover, unknown-outcome handling | Yes | Yes | Yes |
| Rule-based and weighted routing, circuit breakers | Yes | Yes | Yes |
| Sandbox and failure simulator | Yes | Yes | Yes |
| Refunds, basic reconciliation (CSV import, API pull) | Yes | Yes | Yes |
| Credential vault (local master key, Vault Transit) | Yes | Yes | Yes |
| Dashboard, fixed RBAC roles, basic multi-tenant mode | Yes | Yes | Yes |
| SSO (SAML/OIDC), SCIM, custom roles | No | Yes | Yes |
| Cloud KMS / HSM (AWS KMS, GCP KMS, Azure Key Vault, PKCS#11) | No | Yes | Managed |
| Adaptive success-rate routing, advanced reconciliation and analytics | No | Yes | Yes |
| White-label hosted checkout | No | Yes | Yes |

Edition rules:

- **REQ-ED-001** Enterprise code lives only in [`ee/`](ee/) under its own licence
  ([ee/LICENSE](ee/LICENSE)) and is compiled only with `-tags enterprise`. The Community build
  must compile and pass all tests with `ee/` deleted; CI proves this on every pull request.
- **REQ-ED-002** No correctness, security or data-export capability is Enterprise-only
  (idempotency, unknown-outcome handling, signature verification, credential encryption, audit
  log, data export and backup/restore are all Community).
- **REQ-ED-003** Enterprise features are enabled by an offline-verifiable Ed25519-signed licence
  file (`PAYMESH_LICENSE_FILE`). There is no call-home licence server; an expired licence degrades
  Enterprise features to read-only after a grace period of at least 30 days and never stops
  payment processing.
- **REQ-ED-004** The Community Edition sends no telemetry by default (`PAYMESH_TELEMETRY=off`).

## Architecture

```text
             Merchant backend / frontend / mobile app
      REST · Node/TypeScript · Go · Python · PHP · Java · checkout.js
                               │
        ┌──────────────────────▼───────────────────────┐
        │ API layer: TLS (proxy) · auth · tenant ·      │
        │ rate limit · body limit · idempotency ·       │
        │ request ID · API version                      │
        └──────────────────────┬───────────────────────┘
                               │
 ┌──────────────────────── PayMesh core (one Go binary) ─────────────────────────┐
 │ Payment engine ─► Risk engine ─► Routing engine ◄─ Registry ◄─ Health monitor │
 │       │                                                    (circuit breakers) │
 │       ├─► State machine (payments, attempts, refunds, mandates, disputes)     │
 │       ├─► Operation journal (idempotent external operations)                  │
 │       ├─► Refund engine            Reconciliation engine                      │
 │       └─► Outbox ─► Webhook delivery (signed)      Analytics rollups          │
 │ Credential vault (envelope encryption)       Audit log (hash chain + MAC)     │
 └──────────────────────────────┬────────────────────────────────────────────────┘
                                │ Adapter contract 2.0 (adapters/sdk)
     ┌──────────┬─────────┬─────┴────┬─────────┬─────────┬──────────┐
  Razorpay  Cashfree    PayU      Stripe     Adyen    Sandbox    PhonePe
                                │
                          PostgreSQL (system of record; this release does not use Redis or RabbitMQ)
```

Deployment modes (same binary, `paymesh serve api|worker|all`):

```text
Single node (Community default):
  Caddy/Nginx (TLS) ─► paymesh serve all ─► PostgreSQL

High availability:
  Load balancer ─┬─► api replicas (N ≥ 2, stateless)
                 └─  worker replicas (N ≥ 2, jobs claimed with FOR UPDATE SKIP LOCKED)
  PostgreSQL primary + synchronous standby
  (set PAYMESH_RATE_LIMIT_STORE=postgres so the api replicas share rate limits)
```

Payment correctness depends only on PostgreSQL (REQ-ARC-001). Module boundaries are enforced by
lint rules in CI (REQ-ARC-003); provider-specific code lives only under `adapters/<provider>`
(REQ-ARC-004).

## Quick start (sandbox, under 10 minutes)

Requirements: Docker with Compose v2, `openssl`, `curl`.

```bash
git clone https://github.com/DhiravPatel/PayMesh.git paymesh && cd paymesh/deploy/compose
cp .env.example .env
mkdir -p secrets && openssl rand -out secrets/master.key 32 && chmod 0400 secrets/master.key
sudo chown 65532:65532 secrets/master.key   # Linux hosts only (container runs as UID 65532)
docker compose up -d                        # postgres -> migrate (paymesh migrate up) -> paymesh :8080
docker compose exec paymesh paymesh init --tenant-name "Demo Store" --admin-email admin@example.com
#   prints tenant ID, sk_test_..., pk_test_..., dashboard URL and a generated admin password (shown once)
export PAYMESH_SECRET_KEY=sk_test_...
curl -X POST http://localhost:8080/v1/payments -H "Authorization: Bearer $PAYMESH_SECRET_KEY" \
  -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"amount":250000,"currency":"INR","order_id":"order_'$(date +%s)'","payment_method":{"type":"upi","upi":{"flow":"intent"}},"return_url":"https://merchant.example/payment-result"}'
```

Open the `checkout_url` from the response, click **Open the sandbox simulator**, then **Approve**;
a few seconds later `GET /v1/payments/{id}` shows `succeeded`. Each payment needs its own
`order_id`; the example takes one from the clock. From the repository root, `make compose-up` does
the key generation and `docker compose up -d` for you. The full walkthrough, including SDK
examples and local webhook forwarding, is in [docs/quickstart.md](docs/quickstart.md).

Without Docker you need Go 1.26, Node 20.19 or later and an empty PostgreSQL database:

```bash
make web build                              # dashboard, checkout.js and bin/paymesh
export PAYMESH_DATABASE_URL=postgres://user:password@localhost:5432/paymesh
bin/paymesh sandbox start                   # sets up the database, prints the keys and serves :8080
```

## Repository layout

| Path | Contents |
|---|---|
| `cmd/paymesh/` | Single binary: `serve api\|worker\|all`, `migrate`, CLI commands |
| `adapters/sdk/` | Adapter contract 2.0 (package `adaptersdk`), money table, HTTP transport with reach tracking, manifest, redaction |
| `adapters/sdk/testkit/` | Fake provider server, fault transports, offline conformance checks |
| `adapters/<provider>/` | One package per provider; stdlib + `adapters/sdk` only |
| `adapters/all/` | Registration of built-in adapters |
| `internal/` | Core modules; never imported by adapters or SDKs |
| `migrations/` | Forward-only SQL migrations, embedded in the binary |
| `api/openapi.yaml` | OpenAPI 3.1 contract; event JSON Schemas in `api/events/` |
| `web/dashboard/` | React + TypeScript dashboard, the static landing page (served at `/`) and Help page (`/help`, with the production setup guide as a PDF), embedded in the binary |
| `web/checkout/` | checkout.js, embedded in the binary |
| `sdks/<lang>/` | Server SDKs: node, go, python, php, java |
| `ee/` | Enterprise code (separate licence, `-tags enterprise`) |
| `deploy/` | Docker, Compose, Helm, systemd, Caddy, Nginx |
| `test/` | Scenarios, load tests (k6), fixtures |
| `docs/` | Guides, reference, operations, security, ADRs |

## Documentation

- [Quick start](docs/quickstart.md)
- Guides:
  [accepting UPI](docs/guides/accepting-upi.md) ·
  [cards and 3DS](docs/guides/cards-3ds.md) ·
  [saved methods](docs/guides/saved-methods.md) ·
  [recurring payments](docs/guides/recurring-payments.md) ·
  [payment links](docs/guides/payment-links.md) ·
  [payment pages](docs/guides/payment-pages.md) ·
  [UPI QR codes](docs/guides/qr-codes.md) ·
  [virtual accounts](docs/guides/virtual-accounts.md) ·
  [transfers (split payments)](docs/guides/transfers.md) ·
  [bulk payment links and refunds](docs/guides/bulk-operations.md) ·
  [customer portal](docs/guides/customer-portal.md) ·
  [customer data](docs/guides/customer-data.md) ·
  [SMS and WhatsApp](docs/guides/customer-messages.md) ·
  [subscriptions](docs/guides/subscriptions.md) ·
  [analytics](docs/guides/analytics.md) ·
  [scheduled reports](docs/guides/reports.md) ·
  [invoices](docs/guides/invoices.md) ·
  [refunds](docs/guides/refunds.md) ·
  [payouts](docs/guides/payouts.md) ·
  [disputes](docs/guides/disputes.md) ·
  [webhooks](docs/guides/webhooks.md) ·
  [alerts](docs/guides/alerts.md) ·
  [routing rules](docs/guides/routing-rules.md) ·
  [failover behaviour](docs/guides/failover-behaviour.md) ·
  [connection check](docs/guides/connection-check.md) ·
  [going live](docs/guides/going-live-checklist.md) ·
  [switching providers](docs/guides/switching-providers.md) ·
  [sandbox](docs/guides/sandbox.md) ·
  [self-hosting](docs/guides/self-hosting.md) ·
  [upgrading](docs/guides/upgrading.md) ·
  [adapter development](docs/guides/adapter-development.md)
- Reference: [API (OpenAPI 3.1)](api/openapi.yaml) ·
  [configuration](docs/reference/configuration.md) ·
  [error codes](docs/reference/errors/README.md) ·
  [metrics](docs/reference/metrics.md)
- Operations: [runbooks](docs/operations/runbooks/README.md) ·
  [backup and restore](docs/operations/backup-restore.md) · [SLOs](docs/operations/slo.md) ·
  [performance](docs/operations/performance.md)
- Security: [threat model](docs/security/threat-model.md) · [security policy](SECURITY.md)
- [Architecture decision records](docs/adr/)
- Deployment: [Docker Compose](deploy/compose/README.md) · [Helm chart](deploy/helm/paymesh) ·
  [systemd](deploy/systemd) · [Caddy](deploy/caddy/Caddyfile) · [Nginx](deploy/nginx/paymesh.conf)
- Specification: [docs/PayMesh_Specification.md](docs/PayMesh_Specification.md)

## Contributing and security

See [CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md). Report
vulnerabilities privately as described in [SECURITY.md](SECURITY.md); do not open public issues
for security problems.

## Licence

The Community Edition is licensed under the [Apache License 2.0](LICENSE) (see also
[NOTICE](NOTICE)). Code under [`ee/`](ee/) is **not** open source and is covered by the
[PayMesh Enterprise Edition Licence](ee/LICENSE).
