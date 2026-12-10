# Threat model

Version 2: the Phase 0 model (expanded from spec 09 §9.3), brought up to date with the phase 6
security review ([ASVS Level 2 checklist](asvs-l2.md)). Scope: the Community binary
(`paymesh serve api|worker|all`), its PostgreSQL database, the dashboard and checkout.js served by
it, the provider adapters (compiled in, or out-of-process [plugins](../guides/plugins.md) of spec
05 §5.6), and the deployment artifacts in `deploy/`. PayMesh Cloud adds a control plane and
cells; Cloud-only threats are marked.

Method: STRIDE per asset and per trust boundary. Each mitigation names the test or CI control that
verifies it. Residual risk is what remains after the mitigation and must be accepted or reduced.

## Assets

| Asset | Why it matters |
|---|---|
| Merchant API keys (`sk_`, `rk_`, `pk_`) | Control payments, refunds and data of a tenant |
| Provider credentials and provider webhook secrets | Act at the provider on the merchant's account (including refunds) |
| Outbound webhook secrets (`whsec_`) | Forging PayMesh events to merchants |
| Master key (KEK), tenant DEKs, lookup and audit keys, secret pepper | Decrypt every stored secret; sign audit rows; verify every API key and peppered password |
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
  │        │ TB4 in-process adapter call    │ TB5 gRPC (planned)      │
  │        ▼                                ▼                         │
  │  built-in adapters (adapters/*)    out-of-process plugin          │
  │                                    (planned, spec 05 §5.6; not    │
  │                                    built)                         │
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
| T1 | API keys (TB1) | Key stolen from merchant code, logs or repos and replayed | Spoofing | Keys shown once; stored as HMAC-SHA256 verifier with server pepper; restricted keys with scopes; optional IP allowlist; rolling with 0-7 day expiry, once per key (the old key's expiry only shrinks); `sk_live_` prefix for secret scanning; gitleaks in CI; test-mode keys cannot manage users or tenant settings, so a leaked `sk_test_` gives no live access; only owners and admins mint secret keys | REQ-AUTH-001..004; CI `gitleaks`; key auth unit tests; TestRollOnceNeverExtendsOldKey, TestTestKeysCannotManageUsersOrTenant | Leaked full-scope live key is usable until rolled; mitigated by detection ([api-key-leak runbook](../operations/runbooks/api-key-leak.md)) |
| T2 | API keys | Test key used to read live data or probe existence | Information disclosure | Environment on key; test key on live object returns `resource_missing`; key, request-log and audit-log queries filter on environment themselves (not only through RLS); tenant-wide scopes refused to test keys | TST-TEN-004; TestKeyStatementsFilterEnvironmentWithoutRLS, TestAuditEventsEnvironmentScope, TestAdminAccessTenantWideScopesNeedLiveKeys | None known |
| T3 | Tenant data (TB1/TB6) | IDOR / cross-tenant read or write | Information disclosure, Tampering | Tenant derived only from the credential (REQ-TEN-001); `tenant_id` + `environment` in every query; test hook rejects tenant-table queries without a tenant parameter (and `api_keys`/`request_logs` statements without an environment); PostgreSQL RLS as defence in depth, effective because PayMesh runs as an application role without `BYPASSRLS` (T29) | TST-TEN-001..009; TestTenantGuardRejectsUnscopedStatements | Bugs in new queries; mitigated by the test hook and RLS |
| T4 | Platform sub-tenants | Parent key acting on non-child tenant via `PayMesh-Tenant` | Elevation of privilege | `platform:act_as` scope and parent-child check | TST-TEN-009 | — |
| T5 | Provider credentials (DB dump, TB6/TB8) | Database or backup stolen | Information disclosure | Envelope encryption (AES-256-GCM, per-tenant DEK wrapped by KEK outside DB); AAD binds tenant, environment, object, field and key version; no API to read secrets back; master key backed up separately | TST-SEC-001, TST-SEC-002, TST-SEC-004 | Attacker with DB **and** KEK decrypts everything; key separation is an operator responsibility |
| T6 | Provider credentials (process memory) | Secrets leaked in logs, errors, panics or traces | Information disclosure | `Secret` type redacts `String`/`GoString`/`MarshalJSON`/`LogValue`; redacting logger; adapter SDK redaction; log scanning of the full scenario suite | TST-SEC-003; conformance CNF-CRD-03/04, CNF-RED-01..03 | Memory dump of a running process |
| T7 | Payment state (TB3) | Forged or replayed provider webhook marks a payment succeeded or rewrites its provider IDs | Tampering, Spoofing | Per-connection URL and secret; signature verification before any parsing (REQ-WHI-001); replay window for timestamped schemes; dedupe keys derived only from signed content, kept as tombstones for at least 400 days; a webhook whose signed time is older is dropped; Adyen notifications with more than one item refused; a callback never replaces stored provider IDs (a difference triggers an inquiry); inquiry beats webhook on conflict; per-connection rate limit | TST-WHK-001, TST-WHK-009, TST-TEN-006; CNF-WHK-01..10; TestInboundReplayIsDeduplicated, TestWebhookDedupeKeyIgnoresUnsignedEventID, TestSameStateWebhookKeepsProviderIDs | A scheme without a signed time can be replayed after its tombstone expires; it re-applies old facts, which the state machine ignores |
| T8 | Payment state (TB2) | Forged browser return (`return_url`) presented as proof of payment | Spoofing | Return landing is never authoritative; it triggers a status inquiry (skipped for terminal attempts, paced per payment, limited per IP and attempt) and redirects with a non-authoritative hint (REQ-WHI-003) | TST-WHK-008; TestReturnLandingRunsInquiryWithoutWebhook, TestPublicPageLimits | Merchants who trust the redirect hint; documented in guides |
| T9 | Merchant webhooks | Attacker forges a PayMesh webhook to the merchant | Spoofing | HMAC-SHA256 over `timestamp.body`, 300 s tolerance, event ID dedupe; verification helper in every SDK | SDK webhook tests; TST-WHK-007 (rotation) | Merchants who skip verification |
| T10 | Funds | Double charge via failover after an unknown outcome | Tampering (logic) | State-aware failover (06 §6.9.3): no new attempt while any attempt is unknown; operation journal; no resend of non-idempotent creates (REQ-OP-002); parallel-on-unknown off by default and owner-only | Appendix A oracle (`TestAppendixAOracle`), TST-FOV-001..014, TST-IDM-008 | Provider-side duplicates; detected by `payment.duplicate_detected` and reconciliation |
| T11 | Funds | Over-refund through concurrent requests | Tampering | Refundable amount checked and reserved under `SELECT ... FOR UPDATE`; DB invariant refunded + pending <= captured | TST-RCN-006, INV-02 | — |
| T12 | Funds | Unauthorized refund by insider or stolen key | Elevation of privilege | Scoped keys (`refunds:write`), RBAC, re-auth for refunds above threshold (on the rolling total), rolling 24 h refund caps per support user (`refund_limit`) and per API key (`daily_refund_limit`) serialised per actor, audit; unusual refund volume is detected every 5 minutes and e-mailed to the owners; four-eyes approval planned (Enterprise) | RBAC matrix tests, TST-SEC-007; TestActorRefundLimitIsRolling24Hours, TestActorRefundLimitParallelAcrossPayments, TestAPIKeyDailyRefundLimit, TestRefundBurst | Owner/admin abuse; keys without a daily limit; audit trail provides detection |
| T13 | Idempotency | Replay of a stored response to another tenant, environment or caller; key squatting | Information disclosure, DoS | Idempotency scope is (tenant, environment, key); checkout client-secret callers get their own namespace per session; the hash covers the query and, with one, the caller's `customers:read_pii`; stored responses are encrypted and hold no secrets | TST-IDM-004, TST-IDM-005; TestCheckoutIdempotencyNamespace, TestHashTargetBindsPIIScope, TestSealedReplay, TestScrubStoredCheckoutSecret | — |
| T14 | Infrastructure (TB9) | SSRF via merchant webhook URL (metadata service, internal hosts, DNS rebinding) | Elevation of privilege, Information disclosure | HTTPS only in live; resolve and reject private, loopback, link-local, CGNAT, multicast, metadata ranges incl. IPv4-mapped, IPv4-compatible, NAT64 (well-known and local-use) and Teredo IPv6 forms; connect to pinned IP; no redirects; 64 KiB response cap | TST-WHK-006; TestCheckAddr | Operators enabling `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS` |
| T15 | Infrastructure (TB4/TB5) | SSRF or exfiltration through an adapter | Information disclosure | Egress allowlist per adapter from manifest `egress_hosts`, enforced by the core HTTP client adapters use; Helm NetworkPolicy egress allowlist | CNF-REG-04; NetworkPolicy in `deploy/helm` | In-process adapters run with full process privileges, and the allowlist is cooperative (an adapter that opens its own connections bypasses it); code review and network egress controls protect |
| T16 | Adapters (TB5) | Malicious community adapter steals credentials or forges observations | Spoofing, Information disclosure | Run third-party adapters as [plugins](../guides/plugins.md): own process (optionally own OS user), none of PayMesh's environment, only the manifest's credentials of the connection being called and only for that call, file pinned by SHA-256 or Ed25519-signed (required pin in production), manifest pinned at handshake and on every restart, egress proxy limited to manifest hosts over TLS. Answers are trusted no further than the plugin's own connection: observation sources other than `sync_response`, `status_inquiry` and `webhook` are cleared, deadlines capped at 2 min, error and failure text bounded (1000 / 100 bytes), out-of-range durations refused, at most 32 credentials and 64 egress hosts, no wildcard over a single label. A compiled-in adapter runs in-process (T15): review its code, pin its version, restrict egress at the network | TestLaunchedPluginServesTheContract, TestEgressProxy, TestFileVerification, TestChangedManifestIsNotTakenBack, TestBridgeIsTransparent, TestReview31PluginCannotClaimCoreSources, TestReview31ManifestDeadlinesAreCapped, TestReview31ManifestBounds; [malicious-adapter-plugin runbook](../operations/runbooks/malicious-adapter-plugin.md) | A plugin sees the credentials and request data of its own connections; without `user` it shares PayMesh's OS user and could read its files; egress is enforced only if the network blocks direct traffic. The file is verified by path and then executed by path: whoever can write it or its directory can swap it in between. Signatures name no code or version, so an older signed file is accepted. A compiled-in adapter has every credential the process can decrypt |
| T17 | Availability (TB1/TB2/TB3) | Request floods, large or slow bodies, expensive webhook verification, unauthenticated pages that create rows or call providers | Denial of service | Per-tenant rate limits; per-IP and per-object limits on public pages and per-connection limits on `/hooks`; 256 KiB API / 1 MiB `/hooks` body limits at proxy and app; 30 s body read deadline; upload quota per environment; signature check before parsing and DB writes; per-tenant worker and webhook concurrency caps; unpaid checkout sessions purged | TST-WHK-010, load profile "webhook storm" (12 §12.6); TestPublicPageLimits, TestSlowBodyIsCutOff, TestPurgeUnpaidCheckoutSessions | Volumetric attacks need upstream DDoS protection |
| T18 | Dashboard (TB2) | Account takeover (credential stuffing, phishing, invitation abuse) | Spoofing | Argon2id passwords (>= 64 MiB, >= 3 iterations) with a secret pepper; 12–128 characters, common-password list, optional breached-password check; one lockout counter for password, TOTP, re-auth and MFA enable; equal timing for unknown accounts; authenticator app, security keys and single-use recovery codes; `require_mfa` per tenant; password reset links that work once, for 30 minutes, and never replace the second factor; e-mailed notices of security changes and new browsers; SSO (Enterprise); re-auth within 10 min for sensitive actions; invitations bound to one membership, joining an existing account needs its password and second factor; failed sign-ins audited | TST-SEC-007; TestArgon2idParametersMeetREQSEC004, TestSecondFactorFailuresLockAccount, TestPasswordPolicy, TestInvitationOfAnotherTenantCannotTakeOverAccount, TestAuthenticationFailuresAreAudited, TestSecondFactorsOverHTTP, TestPasswordResetOverHTTP, TestTenantRequiresMFA | Tenants that do not turn `require_mfa` on; servers without e-mail send no notices; anyone who knows an address can lock the account for 15 minutes, except in browsers the user signed in from before |
| T19 | Dashboard (TB2) | CSRF (including login CSRF), XSS, clickjacking, session theft | Tampering, Elevation | `__Host-` SameSite=Lax HttpOnly Secure cookie, `X-CSRF-Token` on non-GET, login/logout/invitation acceptance refuse cross-site requests and non-JSON bodies, strict CSP without inline scripts, `frame-ancestors 'none'`, HSTS; 30 min idle / 12 h sessions that users can list and end; sessions end when the tenant is suspended | TST-SEC-006; ZAP baseline (12 §12.4); TestCookieRoutesRefuseCrossSite, TestSessionIdleTimeoutAndMaxAge, TestListAndRevokeOwnSessions | — |
| T20 | Checkout (TB2) | Client secret abuse to read merchant data | Information disclosure | Client secret scoped to one session; public session view excludes metadata and customer data; its idempotency keys are namespaced to the session; the secret is never stored in replayable responses or proxy access logs, and pages move it from the URL to an HttpOnly cookie | API contract tests on `checkout_session_public`; TestCheckoutIdempotencyNamespace; internal/checkout/access_test.go | Session data visible to anyone holding the secret for its lifetime (default 30 min) |
| T21 | Card data (A-7) | PAN enters PayMesh logs/DB in Community | Information disclosure | Provider-hosted fields/redirects only; API bodies must be JSON, and any Luhn-valid 13-19 digit string in any body is rejected and not logged (REQ-PCI-001) | TST-PAY-011, TST-SEC-003; TestFindPAN, TestAPIBodiesMustBeJSON | checkout.js on merchant pages remains in merchant PCI scope (6.4.3/11.6.1) |
| T22 | Logs | PII or secret leakage | Information disclosure, Repudiation | Redacting logger, PII field allowlist, masked VPA, hashed email/phone for correlation; app logs record the path, never the query; the shipped proxies drop client secrets, page tokens and contact values from access logs | TST-SEC-003 | New log statements bypassing the logger; caught by scanning tests. Custom proxy configurations |
| T23 | Audit log | Tampering with or deleting audit records | Tampering, Repudiation | Append-only table, hash chain (each row includes SHA-256 of previous), per-row HMAC under an audit key wrapped by the KEK, gap detection, `paymesh audit anchor` and an hourly anchor log line, `paymesh audit verify [--anchor]` / `POST /v1/admin/audit/verify`; the application role cannot alter the audit tables | TST-SEC-008; TestAuditRewriteWithRehashDetected, TestAuditTailDeletionDetectedByAnchor, TestAuditGapsNeedABrokenLink, TestAuditKeyLoss | Someone with database access can delete the newest rows; only an anchor kept outside the database detects it, so detection is bounded by the anchor interval. Removing every MAC and the key makes verification fail rather than pass |
| T24 | Admin actions | Operator denies having changed routing or credentials, or reading personal data | Repudiation | Every admin and dashboard mutation audited with actor, IP, details; failed sign-ins, lockouts, failed second factors, revoked sessions, refused access and unmasked PII reads audited too | Audit tests; TestAuthenticationFailuresAreAudited, TestCustomerPIIReadsAreAudited, TestAccessDenialsAreAudited | — |
| T25 | Master key (TB7) | KEK file readable by other users or in images | Information disclosure | File mode 0400 checked by `paymesh doctor`; startup fails without key; Docker secret / Kubernetes Secret mount, never baked into images | TST-SEC-005; `doctor` checks | Host root compromise |
| T26 | Supply chain (TB10) | Compromised dependency, CI action or tampered release | Tampering | Pinned versions (`go.sum`, lockfiles), GitHub Actions pinned by commit SHA, base images pinned by digest, Dependabot, `govulncheck`, `gosec`, `npm audit`, container scan (Trivy), SBOM (CycloneDX), cosign keyless signatures, SLSA provenance, reproducible `-trimpath` builds | CI `ci.yml` (`npm-audit` job), `nightly.yml`, `release.yml` | Zero-day in a dependency before advisories exist; Compose service images pinned by tag only |
| T27 | Time | Clock skew breaks signature windows and expiry | Denial of service, Tampering | NTP; `paymesh doctor` clock check; tolerance windows | [clock-skew runbook](../operations/runbooks/clock-skew.md) | — |
| T28 | Cloud only | Cross-region data movement, noisy neighbour, control-plane compromise | Information disclosure, DoS | Home-region pinning (REQ-SAAS-001), cell isolation, per-tenant limits (REQ-SAAS-004), control plane holds no payment data | SaaS test plans (to be written) | Out of scope for Community |
| T29 | Database role (TB6) | PayMesh connects as a superuser or table owner, so RLS and the audit triggers do not apply | Elevation of privilege, Tampering | Owner role runs migrations; PayMesh runs as an application role without CREATE, superuser or `BYPASSRLS` ([database roles](../operations/database-roles.md)); `paymesh doctor` fails on such a role and `serve` logs it | TestDoctorDatabaseRoleChecks | An operator who ignores doctor and the startup log |
| T30 | Database connection (TB6) | Interception of the PostgreSQL connection on a shared network | Information disclosure, Tampering | Production refuses a remote connection that does not verify the server (`PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS`); `paymesh doctor` reports it | TestDatabaseTLSProblem, TestReportDatabaseTLS | An operator can turn the refusal off for a private network |
| T31 | Monitoring endpoints | `/metrics` or `/health/details` reveals tenants, connections or versions | Information disclosure | `PAYMESH_METRICS_TOKEN` bearer check on api and worker; proxies and the Helm ingress block both paths publicly | TestMetricsToken, TestWorkerMetricsRequireToken | `/metrics` without a token is open to whoever reaches the listener |
| T32 | Secret pepper | The example pepper from the repository used in production, letting anyone forge verifiers and tokens | Spoofing | Production and `paymesh doctor` refuse every pepper published in the repository; `make compose-up` generates one | TestProductionRefusesPublishedPepper, TestPublishedPeppersAreDenied | Values not used during a [rotation](../operations/pepper-rotation.md) must be replaced |
| T34 | Plugin channel (TB5) | Another local process calls a plugin's socket or the egress proxy, or a plugin answers as another adapter | Spoofing, Elevation of privilege | Sockets in a private 0700 directory with mode 0600; a random 256-bit bearer token per plugin, compared in constant time; sidecars over mutual TLS 1.3 only; the egress proxy needs each plugin's own password and serves only its manifest hosts, given as plain names or addresses without an IPv6 zone, and judges NAT64 and 6to4 addresses by the IPv4 address they carry; the manifest code must equal the configured code | TestBridgeRefusesStrangers, TestEgressProxy, TestSidecar, TestConfigValidation, TestReview31EgressRefusesZonedTargets, TestReview31EgressRefusesEmbeddedAndReservedAddresses | A process running as PayMesh's own user can read the token from the plugin's environment. A sidecar on a Unix socket is not authenticated back to PayMesh: keep its socket in a directory only PayMesh's and the sidecar's users can write, and pin `manifest_sha256` |
| T35 | Provider reports (TB5) | A forged or altered webhook makes PayMesh download from an address of the attacker's choosing (SSRF) or import a report of another account | Spoofing, Tampering | Only the HMAC-signed file name is used; the address is built from it and the connection's merchant account on Adyen's fixed Customer Area host, the unsigned `reason` URL is ignored; names must match `settlement_detail_report_batch_N.csv`; rows of other merchant accounts are refused on import; a separate Report-user key that can only download reports; files over the import limit are refused | TestReportAvailable, TestFetchReport, TestProviderReportImported, TestAdyenReport | A report a merchant generated by hand under the same batch name is imported too; the live host is taken from Adyen's test example [Unverified] |
| T33 | Customer PII (privacy) | Personal data survives a data-subject erasure in copies (payments, sessions, stored responses, blocklists, logs) | Information disclosure | Erasure covers every copy PayMesh holds (implementation notes §10.14); stored responses encrypted; blocklist identifiers stored as keyed hashes with a mask; a share lock keeps new payments, sessions and mandates from racing an erasure | TestCustomerErasureRemovesPersonalDataEverywhere, TestEraseCustomerDataInBatches, TestBlocklistHashMatchingBackfillAndErasure | Documented exceptions: dispute evidence, unexpired exports, provider-side data ([known limitations](../operations/known-limitations.md)) |

## Key hierarchy and rotation (09 §9.1)

| Key | Stored | Protects | Rotation |
|---|---|---|---|
| KEK (master key) | Outside the database: key file (0400), environment, or Vault Transit | Wraps every DEK, every lookup key, every audit key and the per-value keys of operator MFA secrets | New KEK configured, then `paymesh keys rewrap --old-master-key-file` re-wraps all of them |
| DEK (per tenant, versioned) | `data_keys`, wrapped by the KEK | Secrets (`secrets`) and encrypted fields: customer PII, saved-method tokens, payment details, checkout customers, payment-link contacts, operation and inbound webhook payloads, stored idempotent responses, file chunks | `paymesh keys rotate-dek`: new version, re-encryption of every secret and field, then every retired version nothing references (v1 included) is destroyed: its wrapped key is erased |
| Lookup key (per tenant, versioned) | `lookup_keys`, wrapped by the KEK | Keys the lookup hashes that make encrypted values searchable (customer email and phone: HMAC-SHA256 of the normalised value, tagged with the key version) | Created on first use; independent of DEKs, so DEK rotation never changes a hash. `paymesh keys reindex-lookups --rotate` creates a new version, re-hashes every value from its decrypted plaintext, then destroys the old key |
| Audit key (versioned) | `audit_keys`, wrapped by the KEK (no RLS; DELETE and TRUNCATE refused by a trigger) | The HMAC on every audit row | Re-wrapped by `paymesh keys rewrap`. If the row is lost, the next write creates a new version and rows of the lost version no longer verify |
| Secret pepper | Outside the database: `PAYMESH_SECRET_PEPPER` from a secret store | API key verifiers, peppered dashboard passwords, payment-page and CSRF tokens, blocklist identifier hashes | `PAYMESH_SECRET_PEPPER_PREVIOUS` keeps the old one valid while values are re-keyed as they are used ([procedure](../operations/pepper-rotation.md)). Production refuses the example values published in the repository |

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
| REQ-SEC-001 OWASP ASVS 4.0 L2 baseline | [ASVS 4.0.3 Level 2 checklist](asvs-l2.md), re-run per release; ZAP baseline on dashboard | Release evidence; nightly |
| REQ-SEC-002 TLS 1.2+, HSTS | Reverse proxy configs enforce TLS 1.2+ and HSTS | `deploy/caddy/Caddyfile`, `deploy/nginx/paymesh.conf`, Helm ingress |
| REQ-SEC-003 Strict CSP, `frame-ancestors 'none'`, SameSite, CSRF | Response header tests; TST-SEC-006 | `go test` |
| REQ-SEC-004 Argon2id parameters | `TestArgon2idParametersMeetREQSEC004` | `go test` |
| REQ-SEC-005 No string-built SQL | pgx parameterized queries; lint/test grepping for `fmt.Sprintf`/concatenation near SQL; gosec G201/G202 | `golangci-lint` (gosec), `go test` ([ADR 0005](../adr/0005-handwritten-pgx-queries.md)) |
| REQ-SEC-006 Fuzzing of webhook parsers, money, policy parser, JSON decoding | Go native fuzz targets (webhook parsers of every adapter, money and `Retry-After` parsing, routing policy, JSON decoding, multipart forms, reconciliation CSV), 30 min each | `.github/workflows/nightly.yml`; `make fuzz` |
| REQ-SEC-007 govulncheck, gosec, npm audit/osv-scanner, container scan, secret scan on every PR | `govulncheck`, `gosec`, `npm audit` (dashboard, checkout.js, Node SDK), `gitleaks`, `trivy`; actions pinned by SHA; Dependabot | `.github/workflows/ci.yml`, `.github/dependabot.yml` |
| REQ-SEC-008 Signed releases, SBOM, SLSA provenance | goreleaser + cosign keyless, syft CycloneDX SBOM, SLSA generator | `.github/workflows/release.yml` |
| REQ-SEC-009 Private disclosure, 90-day policy, GitHub advisories | `SECURITY.md` | Repository root |
| REQ-SEC-010 Annual third-party pentest (Cloud) | External engagement; summary in release evidence | Release process |
| REQ-ARC-003/004 Module boundaries | depguard rules: `internal/` cannot import provider adapters; `adapters/` cannot import `internal/`; nothing outside `cmd/` imports `ee/` | `.golangci.yml` |
| REQ-ED-001 Community builds without `ee/` | CI job deletes `ee/` and builds/tests | `.github/workflows/ci.yml` |

## Open items

- Card vault (Enterprise, REQ-PCI-003) requires its own threat model and PCI DSS assessment.
- Review this document at every phase exit and before Cloud beta.
