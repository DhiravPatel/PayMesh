# Threat model

Version 1 (Phase 0 deliverable), expanded from spec 09 §9.3. Scope: the Community binary
(`paymesh serve api|worker|all`), its PostgreSQL database, the dashboard and checkout.js served by
it, provider adapters (in-process and out-of-process plugins), and the deployment artifacts in
`deploy/`. PayMesh Cloud adds a control plane and cells; Cloud-only threats are marked.

Method: STRIDE per asset and per trust boundary. Each mitigation names the test or CI control that
verifies it. Residual risk is what remains after the mitigation and must be accepted or reduced.

## Assets

| Asset | Why it matters |
|---|---|
| Merchant API keys (`sk_`, `rk_`, `pk_`) | Control payments, refunds and data of a tenant |
| Provider credentials and provider webhook secrets | Act at the provider on the merchant's account (including refunds) |
| Outbound webhook secrets (`whsec_`) | Forging PayMesh events to merchants |
| Master key (KEK), tenant DEKs, API key pepper | Decrypt every stored secret; verify every API key |
| Payment state (payments, attempts, operations, refunds) | Money correctness: double charge, lost payment, over-refund |
| Customer PII (name, email, phone, VPA, address, IP) | Privacy, regulatory obligations |
| Dashboard accounts and sessions | Administrative control |
| Audit log | Accountability, non-repudiation |
| Availability of API and `/hooks` | Conversion; provider webhooks retry only for a limited window |
| Build and release pipeline | Supply chain of every self-hosted install |

## Trust boundaries

```text
                Internet (untrusted)
  ┌───────────────┬─────────────────────┬─────────────────────────┐
  │ Merchant       │ Customer browser     │ Payment providers        │
  │ backend (API   │ (checkout.js, hosted │ (webhooks in, API out)   │
  │ keys)          │ checkout, dashboard) │                          │
  └──────┬────────┴──────────┬──────────┴───────────┬─────────────┘
         │ TB1 TLS + API key  │ TB2 TLS + client     │ TB3 TLS + per-connection
         │                    │ secret / session+CSRF│ webhook signature (in),
         │                    │                      │ TLS + credentials (out)
  ═══════╪════════════════════╪══════════════════════╪═════════ reverse proxy (TLS, body limits)
         ▼                    ▼                      ▼
  ┌─────────────────────────────────────────────────────────────────┐
  │ PayMesh process (api / worker)                                   │
  │  auth → tenant resolution → rate limit → idempotency → handler   │
  │  credential vault (decrypt only at call time)                    │
  │        │ TB4 in-process adapter call    │ TB5 gRPC (UDS/mTLS)     │
  │        ▼                                ▼                         │
  │  built-in adapters (adapters/*)    out-of-process plugin (own     │
  │                                    OS user/container, egress-     │
  │                                    restricted)                    │
  └──────┬──────────────────────────────────────┬────────────────────┘
         │ TB6 SQL (TLS, app role, RLS)          │ TB7 KEK access (file 0400 / Vault / KMS)
         ▼                                       ▼
  PostgreSQL (system of record)            Master key / Vault Transit / KMS
         │ TB8 backups (encrypted, separate from KEK)
         ▼
  Backup storage

  Outbound merchant webhooks leave through TB9 (SSRF-filtered egress, no redirects).
  Build pipeline → container registry → operator (TB10: signatures, SBOM, provenance).
```

## STRIDE analysis

| # | Asset / boundary | Threat | STRIDE | Mitigation | Verified by | Residual risk |
|---|---|---|---|---|---|---|
| T1 | API keys (TB1) | Key stolen from merchant code, logs or repos and replayed | Spoofing | Keys shown once; stored as HMAC-SHA256 verifier with server pepper; restricted keys with scopes; optional IP allowlist; rolling with 0-7 day expiry; `sk_live_` prefix for secret scanning; gitleaks in CI | REQ-AUTH-001..004; CI `gitleaks`; key auth unit tests | Leaked full-scope live key is usable until rolled; mitigated by detection ([api-key-leak runbook](../operations/runbooks/api-key-leak.md)) |
| T2 | API keys | Test key used to read live data or probe existence | Information disclosure | Environment on key; test key on live object returns `resource_missing` | TST-TEN-004 | None known |
| T3 | Tenant data (TB1/TB6) | IDOR / cross-tenant read or write | Information disclosure, Tampering | Tenant derived only from the credential (REQ-TEN-001); `tenant_id` + `environment` in every query; test hook rejects tenant-table queries without a tenant parameter; PostgreSQL RLS as defence in depth | TST-TEN-001..009 | Bugs in new queries; mitigated by the test hook and RLS |
| T4 | Platform sub-tenants | Parent key acting on non-child tenant via `PayMesh-Tenant` | Elevation of privilege | `platform:act_as` scope and parent-child check | TST-TEN-009 | — |
| T5 | Provider credentials (DB dump, TB6/TB8) | Database or backup stolen | Information disclosure | Envelope encryption (AES-256-GCM, per-tenant DEK wrapped by KEK outside DB); AAD binds tenant, environment, object, field and key version; no API to read secrets back; master key backed up separately | TST-SEC-001, TST-SEC-002, TST-SEC-004 | Attacker with DB **and** KEK decrypts everything; key separation is an operator responsibility |
| T6 | Provider credentials (process memory) | Secrets leaked in logs, errors, panics or traces | Information disclosure | `Secret` type redacts `String`/`GoString`/`MarshalJSON`/`LogValue`; redacting logger; adapter SDK redaction; log scanning of the full scenario suite | TST-SEC-003; conformance CNF-CRD-03/04, CNF-RED-01..03 | Memory dump of a running process |
| T7 | Payment state (TB3) | Forged provider webhook marks a payment succeeded | Tampering, Spoofing | Per-connection URL and secret; signature verification before any parsing (REQ-WHI-001); replay window for timestamped schemes; dedupe; inquiry beats webhook on conflict | TST-WHK-001, TST-WHK-009, TST-TEN-006; CNF-WHK-01..10 | Provider schemes without timestamps allow replay of an old valid webhook; dedupe key limits effect |
| T8 | Payment state (TB2) | Forged browser return (`return_url`) presented as proof of payment | Spoofing | Return landing is never authoritative; it triggers a status inquiry and redirects with a non-authoritative hint (REQ-WHI-003) | TST-WHK-008 | Merchants who trust the redirect hint; documented in guides |
| T9 | Merchant webhooks | Attacker forges a PayMesh webhook to the merchant | Spoofing | HMAC-SHA256 over `timestamp.body`, 300 s tolerance, event ID dedupe; verification helper in every SDK | SDK webhook tests; TST-WHK-007 (rotation) | Merchants who skip verification |
| T10 | Funds | Double charge via failover after an unknown outcome | Tampering (logic) | State-aware failover (06 §6.9.3): no new attempt while any attempt is unknown; operation journal; no resend of non-idempotent creates (REQ-OP-002); parallel-on-unknown off by default and owner-only | Appendix A oracle (`TestAppendixAOracle`), TST-FOV-001..014, TST-IDM-008 | Provider-side duplicates; detected by `payment.duplicate_detected` and reconciliation |
| T11 | Funds | Over-refund through concurrent requests | Tampering | Refundable amount checked and reserved under `SELECT ... FOR UPDATE`; DB invariant refunded + pending <= captured | TST-RCN-006, INV-02 | — |
| T12 | Funds | Unauthorized refund by insider or stolen key | Elevation of privilege | Scoped keys (`refunds:write`), RBAC, re-auth for refunds above threshold, four-eyes (Enterprise), per-key daily refund limits, audit | RBAC matrix tests, TST-SEC-007 | Owner/admin abuse; audit trail provides detection |
| T13 | Idempotency | Replay of a stored response to another tenant or environment | Information disclosure | Idempotency scope is (tenant, environment, key) | TST-IDM-004, TST-IDM-005 | — |
| T14 | Infrastructure (TB9) | SSRF via merchant webhook URL (metadata service, internal hosts, DNS rebinding) | Elevation of privilege, Information disclosure | HTTPS only in live; resolve and reject private, loopback, link-local, CGNAT, multicast, metadata ranges incl. IPv4-mapped IPv6; connect to pinned IP; no redirects; 64 KiB response cap | TST-WHK-006 | Operators enabling `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS` |
| T15 | Infrastructure (TB4/TB5) | SSRF or exfiltration through an adapter | Information disclosure | Egress allowlist per adapter from manifest `egress_hosts`; adapters use only the core HTTP client; Helm NetworkPolicy egress allowlist | CNF-REG-04; NetworkPolicy in `deploy/helm` | In-process adapters run with full process privileges; only code review protects |
| T16 | Adapters (TB5) | Malicious community plugin steals credentials or forges observations | Spoofing, Information disclosure | Out-of-process isolation (own user/container), credentials per call only and only manifest-declared fields, egress restricted, signed plugins (Enterprise), manifest hash at handshake | Plugin handshake tests; [malicious-adapter-plugin runbook](../operations/runbooks/malicious-adapter-plugin.md) | Credentials passed to a malicious plugin during calls are exposed |
| T17 | Availability (TB1/TB3) | Request floods, large bodies, expensive webhook verification | Denial of service | Per-tenant rate limits; 256 KiB API / 1 MiB `/hooks` body limits at proxy and app; signature check before parsing and DB writes; per-tenant worker and webhook concurrency caps | TST-WHK-010, load profile "webhook storm" (12 §12.6) | Volumetric attacks need upstream DDoS protection |
| T18 | Dashboard (TB2) | Account takeover (credential stuffing, phishing) | Spoofing | Argon2id passwords (>= 64 MiB, >= 3 iterations); TOTP MFA; SSO (Enterprise); re-auth within 10 min for sensitive actions | TST-SEC-007; auth tests | Users without MFA |
| T19 | Dashboard (TB2) | CSRF, XSS, clickjacking | Tampering, Elevation | SameSite=Lax HttpOnly Secure cookie, `X-CSRF-Token` on non-GET, strict CSP without inline scripts, `frame-ancestors 'none'`, HSTS | TST-SEC-006; ZAP baseline (12 §12.4) | — |
| T20 | Checkout (TB2) | Client secret abuse to read merchant data | Information disclosure | Client secret scoped to one session; public session view excludes metadata and customer data | API contract tests on `checkout_session_public` | Session data visible to anyone holding the secret for its lifetime (default 30 min) |
| T21 | Card data (A-7) | PAN enters PayMesh logs/DB in Community | Information disclosure | Provider-hosted fields/redirects only; any Luhn-valid 13-19 digit string in any field rejected and not logged (REQ-PCI-001) | TST-PAY-011, TST-SEC-003 | checkout.js on merchant pages remains in merchant PCI scope (6.4.3/11.6.1) |
| T22 | Logs | PII or secret leakage | Information disclosure, Repudiation | Redacting logger, PII field allowlist, masked VPA, hashed email/phone for correlation | TST-SEC-003 | New log statements bypassing the logger; caught by scanning tests |
| T23 | Audit log | Tampering with or deleting audit records | Tampering, Repudiation | Append-only table, hash chain (each row includes SHA-256 of previous), periodic anchor export, `paymesh audit verify` / `POST /v1/admin/audit/verify` | TST-SEC-008 | DB superuser can rewrite the chain after the last anchor; anchors bound this |
| T24 | Admin actions | Operator denies having changed routing or credentials | Repudiation | Every admin and dashboard mutation audited with actor, IP, details | Audit tests | — |
| T25 | Master key (TB7) | KEK file readable by other users or in images | Information disclosure | File mode 0400 checked by `paymesh doctor`; startup fails without key; Docker secret / Kubernetes Secret mount, never baked into images | TST-SEC-005; `doctor` checks | Host root compromise |
| T26 | Supply chain (TB10) | Compromised dependency or tampered release | Tampering | Pinned versions (`go.sum`, lockfiles), `govulncheck`, `gosec`, `npm audit`/`osv-scanner`, container scan, SBOM (CycloneDX), cosign keyless signatures, SLSA provenance, reproducible `-trimpath` builds | CI `ci.yml`, `nightly.yml`, `release.yml` | Zero-day in a dependency before advisories exist |
| T27 | Time | Clock skew breaks signature windows and expiry | Denial of service, Tampering | NTP; `paymesh doctor` clock check; tolerance windows | [clock-skew runbook](../operations/runbooks/clock-skew.md) | — |
| T28 | Cloud only | Cross-region data movement, noisy neighbour, control-plane compromise | Information disclosure, DoS | Home-region pinning (REQ-SAAS-001), cell isolation, per-tenant limits (REQ-SAAS-004), control plane holds no payment data | SaaS test plans (to be written) | Out of scope for Community |

## Key hierarchy and rotation (09 §9.1)

| Key | Stored | Protects | Rotation |
|---|---|---|---|
| KEK (master key) | Outside the database: key file (0400), environment, or Vault Transit | Wraps every DEK, every lookup key and the per-value keys of operator MFA secrets | New KEK configured, then `paymesh keys rewrap --old-master-key-file` re-wraps all of them |
| DEK (per tenant, versioned) | `data_keys`, wrapped by the KEK | Secrets (`secrets`) and encrypted fields: customer PII, saved-method tokens, payment details, checkout customers, payment-link contacts, operation and inbound webhook payloads, file chunks | `paymesh keys rotate-dek`: new version, re-encryption of every secret and field, then every retired version nothing references (v1 included) is destroyed: its wrapped key is erased |
| Lookup key (per tenant, versioned) | `lookup_keys`, wrapped by the KEK | Keys the lookup hashes that make encrypted values searchable (customer email and phone: HMAC-SHA256 of the normalised value, tagged with the key version) | Created on first use; independent of DEKs, so DEK rotation never changes a hash. `paymesh keys reindex-lookups --rotate` creates a new version, re-hashes every value from its decrypted plaintext, then destroys the old key |

- A lookup hash is deterministic within a tenant, so equal values have equal hashes: someone
  with database access learns which customers share an email or phone, but not the value. With
  the database **and** the KEK (hence the lookup key) an attacker can confirm guessed values;
  after such an exposure rotate the KEK, the DEKs and the lookup keys (`reindex-lookups --all
  --rotate`). Hashes of different tenants are unrelated.
- Upgrade from installations whose lookup hashes were keyed with DEK v1: searches also try that
  form while DEK v1 exists. `paymesh keys rotate-dek` (or `reindex-lookups`) re-hashes those
  values under the lookup key, and DEK v1 is kept until none is left, then destroyed like any
  other retired DEK.
- Re-encryption and re-indexing run online. Writers use the active key; a re-hash is a
  compare-and-set on the old hash, so a customer updated or anonymised meanwhile keeps the
  writer's value; a retired key is destroyed only when no row references it.

## Application security requirements and CI controls (09 §9.5)

| Requirement | Control | Where |
|---|---|---|
| REQ-SEC-001 OWASP ASVS 4.0 L2 baseline | ASVS checklist review per release; ZAP baseline on dashboard | Release evidence; nightly |
| REQ-SEC-002 TLS 1.2+, HSTS | Reverse proxy configs enforce TLS 1.2+ and HSTS | `deploy/caddy/Caddyfile`, `deploy/nginx/paymesh.conf`, Helm ingress |
| REQ-SEC-003 Strict CSP, `frame-ancestors 'none'`, SameSite, CSRF | Response header tests; TST-SEC-006 | `go test` |
| REQ-SEC-004 Argon2id parameters | Unit test asserting parameters | `go test` |
| REQ-SEC-005 No string-built SQL | pgx parameterized queries; lint/test grepping for `fmt.Sprintf`/concatenation near SQL; gosec G201/G202 | `golangci-lint` (gosec), `go test` ([ADR 0005](../adr/0005-handwritten-pgx-queries.md)) |
| REQ-SEC-006 Fuzzing of webhook parsers, money, policy parser, JSON decoding | Go native fuzz targets, 30 min each | `.github/workflows/nightly.yml` |
| REQ-SEC-007 govulncheck, gosec, npm audit/osv-scanner, container scan, secret scan on every PR | `govulncheck`, `gosec`, `gitleaks`, `trivy` | `.github/workflows/ci.yml` |
| REQ-SEC-008 Signed releases, SBOM, SLSA provenance | goreleaser + cosign keyless, syft CycloneDX SBOM, SLSA generator | `.github/workflows/release.yml` |
| REQ-SEC-009 Private disclosure, 90-day policy, GitHub advisories | `SECURITY.md` | Repository root |
| REQ-SEC-010 Annual third-party pentest (Cloud) | External engagement; summary in release evidence | Release process |
| REQ-ARC-003/004 Module boundaries | depguard rules: `internal/` cannot import provider adapters; `adapters/` cannot import `internal/`; nothing outside `cmd/` imports `ee/` | `.golangci.yml` |
| REQ-ED-001 Community builds without `ee/` | CI job deletes `ee/` and builds/tests | `.github/workflows/ci.yml` |

## Open items

- Threat model for the out-of-process plugin protocol once `plugin/proto` exists.
- Rate of webhook replay for providers without timestamped signatures (Razorpay): quantify and
  decide whether to add a PayMesh-side freshness check using event timestamps.
- Card vault (Enterprise, REQ-PCI-003) requires its own threat model and PCI DSS assessment.
- Review this document at every phase exit and before Cloud beta.
