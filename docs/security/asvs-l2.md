# OWASP ASVS 4.0.3 Level 2 checklist

REQ-SEC-001 asks for an ASVS Level 2 baseline. This page records the review done for it: every Level 2
requirement, its status, the code or test that shows it, and what is still open. Requirements are
cited by ID and section only. The wording of each one is in the
[OWASP ASVS](https://owasp.org/www-project-application-security-verification-standard/) project, version 4.0.3.

**Scope**: the Community binary (`paymesh serve`), its HTTP API, the dashboard, the hosted checkout
pages and checkout.js, the built-in adapters, the CLI, and the deployment files in `deploy/`. Cloud
and Enterprise-only features are marked N/A where they would apply.

**Method**: four reviewers each took a group of chapters (V2–V4; V5, V12, V13; V9–V11, V14; V1, V6–V8).
They read the code, ran it, and proved each finding before reporting it. A proof was either a
throwaway white-box test against the repository or a black-box run against a running instance.
Each confirmed finding was then fixed with a regression test. The statuses below are after those
fixes.

**Statuses**

| Status | Meaning |
|---|---|
| Pass | The code meets the requirement; the evidence names the file or test that shows it |
| Partial | Part of the requirement is met; the note says what is missing |
| Fail | Not met |
| N/A | Does not apply to PayMesh; the note says why |
| Process | An organisational requirement; the evidence names what in the repository supports it |

Re-run this review before each release and when a change touches authentication, sessions,
access control, cryptography or a public endpoint. The
[threat model](threat-model.md) lists the threats these controls answer.

## Summary

| Status | Before fixes | Now |
|---|---|---|
| Pass | 119 | 170 |
| Partial | 69 | 40 |
| Fail | 25 | 3 |
| N/A | 37 | 37 |
| Process | 9 | 9 |
| **Total** | 259 | 259 |

| Chapter | Pass | Partial | Fail | N/A | Process |
|---|---|---|---|---|---|
| V1 Architecture, Design and Threat Modeling | 28 | 4 | 0 | 0 | 6 |
| V2 Authentication | 26 | 3 | 3 | 20 | 1 |
| V3 Session Management | 14 | 1 | 0 | 3 | 0 |
| V4 Access Control | 7 | 2 | 0 | 0 | 0 |
| V5 Validation, Sanitization and Encoding | 21 | 4 | 0 | 5 | 0 |
| V6 Stored Cryptography | 11 | 1 | 0 | 1 | 0 |
| V7 Error Handling and Logging | 11 | 1 | 0 | 0 | 0 |
| V8 Data Protection | 9 | 5 | 0 | 0 | 1 |
| V9 Communication | 1 | 6 | 0 | 0 | 0 |
| V10 Malicious Code | 1 | 1 | 0 | 2 | 1 |
| V11 Business Logic | 5 | 3 | 0 | 0 | 0 |
| V12 Files and Resources | 13 | 1 | 0 | 1 | 0 |
| V13 API and Web Service | 8 | 1 | 0 | 4 | 0 |
| V14 Configuration | 15 | 7 | 0 | 1 | 0 |

## Findings and their resolution

Every confirmed finding from the review, grouped by reviewer (A: V2–V4; B: V5, V12, V13; C: V9–V11,
V14; D: V1, V6–V8). Severity is as reported, before the fix. "Same fix as" means one change closed
both findings. Fix details are in [implementation notes §10.14](../dev/IMPLEMENTATION_NOTES.md#1014-security-hardening-phase-6).

| ID | Severity | Finding | Status | Fix | Regression tests |
|---|---|---|---|---|---|
| A-1 | Critical | Test-mode secret keys could manage users and tenant settings, so a developer could make themselves admin, and a leaked `sk_test_` key gave live admin access | Fixed | Tenant-wide scopes (`users:write`, `tenant:write`) are refused to test-mode keys; only owners and admins mint secret keys; others mint restricted keys within their own scopes or publishable keys | TestAdminAccessTenantWideScopesNeedLiveKeys, TestTestKeysCannotManageUsersOrTenant, TestRBACRouteEnforcement |
| A-2 | High | Another tenant could take over an account through an invitation | Fixed | Invitation tokens are bound to one user, tenant and role; a token sets a password only on a never-activated account created by its own tenant, otherwise the current password is required; wrong passwords count towards the token's 5 attempts and the account lockout | TestInvitationOfAnotherTenantCannotTakeOverAccount, TestStaleInvitationCannotResetActivePassword, TestInvitationTokenLimitsPasswordGuesses |
| A-3 | Medium | Environment isolation of API keys and request logs relied only on RLS, which a superuser database role bypasses | Fixed | Those statements filter on environment themselves; the test hook rejects statements on these tables without an environment parameter; `paymesh doctor` reports a role that bypasses RLS | TestKeyStatementsFilterEnvironmentWithoutRLS, TestKeyAndRequestLogQueriesFilterEnvironment, TestTenantGuardRejectsUnscopedStatements |
| A-4 | Medium | The audit log was not separated by environment | Fixed | API keys list only their own environment's events (plus events without one); dashboard sessions can filter by environment | TestListEnvironment, TestAuditEventsEnvironmentScope |
| A-5 | Medium | Admins and secret keys could disable owners | Fixed | Changing an owner's status or refund limit requires an owner | TestInvitationTakeoverAndOwnerRules |
| A-6 | Medium | Wrong TOTP codes and wrong re-authentication passwords never locked the account | Fixed | One failure counter for every check (password, TOTP at login, re-auth, current password at change, MFA enable); 10 failures lock for 15 minutes | TestSecondFactorFailuresLockAccount, TestReauthAndMFAFailuresCountTowardsLockout |
| A-7 | Medium | The support refund limit applied per refund, so it could be split; the daily limit in the threat model did not exist | Fixed | Rolling 24 h caps per support user (`refund_limit`) and per API key (`daily_refund_limit`), serialised per actor with an advisory lock; the re-auth threshold also uses the rolling total | TestActorRefundLimitIsRolling24Hours, TestActorRefundLimitParallelAcrossPayments, TestRefundReauthThresholdCountsRollingTotal, TestAPIKeyDailyRefundLimit |
| A-8 | Low | Dashboard sessions kept working on a suspended tenant | Fixed | Every authenticated request requires an active membership of an active tenant | TestSessionRequiresActiveTenantMembership, TestSuspendedTenantEndsDashboardSessions |
| A-9 | Low | Session lifetimes were too long (12 h idle, 7 days absolute) and users could not see or end sessions | Fixed | 30 min idle and 12 h absolute by default (`PAYMESH_SESSION_IDLE_TIMEOUT`, `PAYMESH_SESSION_MAX_AGE`); list and revoke sessions in the API and the dashboard; `__Host-` cookie over HTTPS | TestSessionIdleTimeoutAndMaxAge, TestListAndRevokeOwnSessions, TestDashboardSessionsListAndRevoke, TestSecureSessionCookieUsesHostPrefix |
| A-10 | Low | Login CSRF: a cross-site form could sign a browser into the attacker's account | Fixed | Login, logout and invitation acceptance refuse cross-site requests (Sec-Fetch-Site, then Origin) and accept JSON bodies only | TestCookieRoutesRefuseCrossSite |
| A-11 | Low | Account enumeration: login timing and invitations revealed which addresses had accounts | Fixed | A dummy Argon2id hash runs on every failure path; inviting an existing address answers exactly like a new one and adds no membership until the user accepts | TestLoginFailuresTakeComparableTime, TestInviteExistingAccountRevealsNothingAndWaitsForConsent, TestInvitationAnswersAlikeAndAdoptsAbandonedAccounts |
| A-12 | Low | Rolling an already-rolled key extended the old key's life | Fixed | A key can be rolled once (409 `state_transition_invalid` after that); the old key's expiry can only shrink | TestRollOnceNeverExtendsOldKey, TestRollAPIKeyTwiceRefused |
| A-13 | Info | `GET /v1/admin/tenant` was open to restricted keys | Fixed | The route uses the admin access check; restricted keys get 403 | TestRBACRouteEnforcement |
| A-14 | Info | Level 2 authentication requirements not met (not exploitable) | Partly fixed (see open gaps) | Maximum length 128; common-password list and optional breached-password check; peppered password hashes; show-password toggle and strength meter; REQ-SEC-004 parameter test; TOTP required when accepting an invitation to an MFA account. Not done: WebAuthn, notifications of security changes, MFA recovery codes | TestPasswordLengthLimits, TestArgon2idParametersMeetREQSEC004, TestPasswordPolicy, TestHIBPBreachCheck, TestPepperedPasswordHash, TestInvitationAcceptancePolicyAndMFA, PasswordField.test.tsx |
| B-1 | Medium | Anonymous checkout callers shared the merchant's Idempotency-Key namespace (key squatting, key-existence oracle) | Fixed | Keys sent with a checkout client secret are stored as `cs:<session>:<key>`; client secrets and secret URL queries are removed from stored responses | TestCheckoutIdempotencyNamespace, TestScrubStoredCheckoutSecret |
| B-2 | Medium | Content-Type was not enforced, so a non-JSON media type bypassed the card-number filter (REQ-PCI-001) | Fixed | A non-empty API body must be `application/json` (415 `unsupported_media_type`); the card-number filter scans every non-multipart body | TestAPIBodiesMustBeJSON, TestFindPAN |
| B-3 | Low | Login CSRF and forced logout through cross-site `text/plain` bodies | Fixed | Same fix as A-10 | TestCookieRoutesRefuseCrossSite |
| B-4 | Medium | Unauthenticated, unthrottled checkout-session creation through payment links; sessions never purged | Fixed | Public page limits per IP and per link token; completing a link expires its other sessions; unpaid expired sessions are purged after 30 days | TestPublicPageLimits, TestPaymentLinkMaxUsesClosesEarlierSessions, TestPurgeUnpaidCheckoutSessions |
| B-5 | Low | `GET /checkout/return/{attempt_id}` was unthrottled and called the provider on every hit | Fixed | Limited per IP and per attempt; terminal attempts skip the inquiry; inquiries are paced per payment | TestPublicPageLimits, TestReturnLandingRunsInquiryWithoutWebhook |
| B-6 | Low | NUL characters in JSON strings caused a retryable 500, including on the login endpoint | Fixed | `\u0000` is refused at decoding (400); text PostgreSQL cannot store maps to 400 | TestDecodeBytesRejectsNUL, TestErrorMapsUnstorableText, FuzzDecodeBytes |
| B-7 | Low | File uploads had no content validation, no malware scanning and no per-tenant quota | Fixed (scanner not shipped) | Types are sniffed from content (evidence: PDF, PNG, JPEG; reports: text, stored as CSV); a Scan hook runs before storage; per-environment quota of 50 000 files and 5 GiB | TestUploadHandler |
| C-1 | Medium | A captured provider webhook could be replayed and was stored and processed again | Fixed | Dedupe keys come only from signed content; keys are kept as tombstones for at least 400 days; webhooks with a signed time older than that are dropped; Adyen batches with more than one item are refused | TestInboundReplayIsDeduplicated, TestWebhookDedupeKeyIgnoresUnsignedEventID, TestWebhookUnsignedFieldsIgnored, TestWebhookVerify |
| C-2 | Medium | A replayed PayU callback overwrote the provider payment ID used for refunds | Fixed | Stored provider IDs are never replaced by a callback in the same state (a difference triggers an inquiry); a success without a provider ID is inquired; PayU refunds resolve the ID through `verify_payment` | TestSameStateWebhookKeepsProviderIDs, TestWebhookSuccessWithoutProviderIDIsInquired, TestCreateRefundResolvesPayment |
| C-3 | Medium | Refund limits could be split, and the per-key daily limit did not exist | Fixed | Same fix as A-7 | TestActorRefundLimitIsRolling24Hours, TestAPIKeyDailyRefundLimit |
| C-4 | Medium | An unauthenticated URL triggered unthrottled provider status inquiries | Fixed | Same fix as B-5 | TestPublicPageLimits, TestReturnLandingRunsInquiryWithoutWebhook |
| C-5 | Low | Payment links allowed unlimited session creation and did not enforce `max_uses` | Fixed | Same fix as B-4; Pay is refused on a used-up, deactivated or expired link | TestPaymentLinkMaxUsesClosesEarlierSessions, TestPublicPageLimits |
| C-6 | Low | `/metrics` was public on the app listener and its protection could not be configured | Fixed | `PAYMESH_METRICS_TOKEN` (bearer, constant-time) protects `/metrics` on api and worker; the Helm ingress blocks `/metrics` and `/health/details`; the ServiceMonitor sends the token | TestMetricsToken, TestWorkerMetricsRequireToken |
| C-7 | Low | Production mode and `paymesh doctor` accepted the published development pepper | Fixed | Production refuses every pepper published in the repository; `paymesh doctor` fails on it | TestProductionRefusesPublishedPepper, TestPublishedPeppersAreDenied, TestDoctorFailsOnPublishedPepperAndPlainHTTPVault |
| C-8 | Low | Request bodies had no read deadline | Fixed | 30 s to read a body (2 min for streamed uploads), then the connection is cut | TestSlowBodyIsCutOff |
| C-9 | Low | CI supply-chain gaps (no JavaScript dependency audit, actions and base images by tag) | Fixed | Every action pinned by commit SHA (except slsa-github-generator, which must be used by tag); base images pinned by digest; `npm audit` job; Dependabot | CI (workflow checks) |
| C-10 | Low | Database TLS was not server-authenticated | Mitigated (warning) | `paymesh doctor` warns and production logs a warning when a remote database connection does not verify the server certificate; `verify-full` documented | TestDatabaseTLSProblem |
| C-11 | Info | Header inconsistencies and documentation drift | Partly fixed | Proxies add security headers only when PayMesh did not, so `no-referrer` on checkout survives; access logs drop secrets and contact values; plugin documentation corrected. Adyen SDK SRI not added | TestDoctorConfigChecks (cookie); proxy configs reviewed, not run |
| D-1 | High | Another tenant could take over a pending invitation | Fixed | Same fix as A-2 | TestInvitationOfAnotherTenantCannotTakeOverAccount, TestInvitationTakeoverAndOwnerRules |
| D-2 | Medium | Inviting by email revealed and silently added other tenants' users | Fixed | Same answer whether the account exists; no membership until the user accepts with their current password | TestInviteExistingAccountRevealsNothingAndWaitsForConsent |
| D-3 | Medium | Customer deletion left personal data behind; stored responses and client secrets were plaintext | Fixed (exceptions documented) | Erasure covers payment details, checkout sessions, mandates, stored responses, request-log IPs and blocklist display values, in batches; stored idempotent responses are encrypted with the tenant DEK and drop client secrets | TestCustomerErasureRemovesPersonalDataEverywhere, TestEraseCustomerDataInBatches, TestScrubPersonalData, TestSealedReplay |
| D-4 | Medium | The audit hash chain could not detect deleted or rewritten records | Fixed (tail deletion needs an anchor) | Per-row HMAC under a random audit key wrapped by the KEK; gap detection; `paymesh audit anchor`, `paymesh audit verify --anchor` and an hourly anchor log line | TestAuditRewriteWithRehashDetected, TestAuditTailDeletionDetectedByAnchor, TestAuditGapsNeedABrokenLink, TestAuditKeyLoss, TestAuditAnchorJob |
| D-5 | Medium (Compose) | The Compose stack connected to PostgreSQL as a superuser over an unencrypted connection | Fixed (plaintext kept on the Compose private network) | Compose, Helm and systemd run migrations as the owner and PayMesh as an application role without CREATE or BYPASSRLS; doctor fails on a superuser or BYPASSRLS role | TestDoctorDatabaseRoleChecks; end-to-end run on a private PostgreSQL 18 cluster |
| D-6 | Low | Production accepted the published placeholder pepper and a plain-HTTP Vault Transit address | Fixed | Same fix as C-7; Vault Transit addresses must be `https` unless the host is loopback | TestVaultTransitAddressNeedsHTTPS, TestDoctorFailsOnPublishedPepperAndPlainHTTPVault |
| D-7 | Low | NUL in JSON caused a 500, including on the unauthenticated login endpoint | Fixed | Same fix as B-6 | TestDecodeBytesRejectsNUL, TestErrorMapsUnstorableText |
| D-8 | Low | Security events and personal-data reads were not logged with account context | Fixed | Audit events `user.login_failed`, `user.locked`, `user.reauth_failed`, `user.mfa_failed`, `user.session_revoked` and `customer.pii_read` | TestAuthenticationFailuresAreAudited, TestCustomerPIIReadsAreAudited |
| D-9 | Low | No dependency scan of the JavaScript code in CI, although the docs claimed one | Fixed | Same fix as C-9 (`npm audit` for web/dashboard, web/checkout and sdks/node) | CI `npm-audit` job |
| D-10 | Low | Blocklist entries stored email, phone and UPI address in plaintext | Fixed | Stored as a keyed HMAC (pepper; tenant, environment, kind) plus a masked display value; existing entries are converted by an hourly backfill job | TestBlocklistHashMatchingBackfillAndErasure, TestMaskEntry |

## Open gaps

Requirements still marked Fail or Partial, with the reason. Accepted limitations are also in [known limitations](../operations/known-limitations.md).

| Requirement | Status | Why |
|---|---|---|
| V1.6.1 | Partial | KEK, DEK, lookup and audit keys have a defined lifecycle. The secret pepper has none: changing it invalidates API keys, peppered dashboard passwords, page and CSRF tokens and blocklist hashes, and there is no dual-pepper path. |
| V1.6.3 | Partial | KEK, DEK, lookup and audit keys are replaceable online. The pepper is not (see V1.6.1). |
| V1.9.1 | Partial | A remote database without certificate verification is a doctor warning and a startup warning in production, not refused (C-10). Compose keeps `sslmode=disable` on its private bridge network. |
| V1.9.2 | Partial | `sslmode=verify-full` is documented and checked by doctor, but `require` is still accepted (C-10). |
| V2.2.3 | Fail | PayMesh has no e-mail or other notification channel, so users are not told about security-relevant changes; the changes are audited (A-14, open). |
| V2.3.1 | Partial | Unused invitation tokens of the same tenant are deleted when one is accepted, and a token never resets an active account's password (A-2 fixed). The owner password generated by `init`/`sandbox start` still never expires. |
| V2.3.2 | Fail | No WebAuthn or FIDO authenticator (A-14, open). |
| V2.5.1 | Partial | PayMesh has no delivery channel; the admin forwards the link. |
| V2.5.5 | Fail | No notification when a password or MFA setting changes: there is no notification channel (A-14, open). |
| V2.8.5 | Partial | Reuse is neither logged as such nor notified. |
| V3.7.1 | Partial | Test keys can no longer manage users or the tenant (A-1). Live secret keys, minted only by owners and admins, still do so without step-up: keys are machine credentials (spec 04 §4.11). |
| V4.3.1 | Partial | MFA is optional; owners/admins cannot be required to use it; no WebAuthn (A-14). |
| V4.3.3 | Partial | Refund limits are rolling 24 h totals and cannot be split (A-7 fixed). Four-eyes approval is an Enterprise feature that does not exist yet; API keys are exempt from step-up by design. |
| V5.1.3 | Partial | Content-Type is enforced and NUL refused (B-2, B-6). Free-text fields (descriptions, names, addresses) still accept any other code point; they are stored and output-encoded, not allow-listed. |
| V5.1.4 | Partial | NUL is refused everywhere. There is no allowed-character definition for free text. |
| V5.1.5 | Partial | No per-tenant allow-list of return domains: any tenant or sub-tenant can make the PayMesh domain 303 to any https host via `/checkout/return/{att}` (tenant-controlled, not an anonymous open redirect). |
| V5.2.2 | Partial | NUL is refused; other characters in free text are accepted and encoded on output. |
| V6.4.2 | Partial | With LocalKEK the raw KEK is in process memory. Plaintext DEKs are cached for 5 minutes and never zeroed, which is inherent to envelope encryption. |
| V7.2.2 | Partial | Access-control failures are logged without the actor id and are not in the audit log. |
| V8.1.4 | Partial | There are no alerts on 401/403/429 spikes or abnormal request volume per IP or user. |
| V8.2.2 | Partial | The client secret is a bearer for that checkout session and readable by any script on the origin. |
| V8.3.1 | Partial | Checkout client secrets and payment-page tokens still travel in query strings, so they stay in browser history (see V13.1.3). |
| V8.3.6 | Partial | The DEK cache (internal/vault/vault.go) and LocalKEK bytes are never zeroed; Go GC limits what is possible. |
| V8.3.8 | Partial | Customer records are kept until the merchant erases them; there is no automatic age-based purge of customers or payment details. |
| V9.1.1 | Partial | The app listener is plain HTTP by design (TLS at the proxy). Helm `ingress.tls: []` by default (deploy/helm/paymesh/values.yaml), so a Helm install serves plain HTTP unless the operator adds TLS. Compose defaults to http://localhost (development). |
| V9.1.2 | Partial | Configuration review only: no TLS scanner was available or run. Helm ingress ciphers depend on the operator's controller. |
| V9.2.1 | Partial | Outbound HTTPS is verified. Database connections with `sslmode=require` are accepted with a warning (C-10). |
| V9.2.2 | Partial | Plaintext remains possible for the database (warned), the OTLP exporter (`http://` accepted) and the app listener behind the proxy. |
| V9.2.3 | Partial | Database connections are server-authenticated only with `verify-full`/`verify-ca`; other modes are warned about (C-10). |
| V9.2.4 | Partial | Go outbound clients (providers, merchant webhooks, OTLP) do no revocation checking (crypto/tls has none). |
| V10.3.2 | Partial | checkout.js loads provider SDKs from provider CDNs without SRI; no adapter sets `script_integrity` (C-11). There is no plugin host, so plugin signing does not apply yet. |
| V11.1.6 | Partial | When a link reaches `max_uses` its other open sessions are expired and Pay is refused on a used-up or inactive link (C-5). Payments already in flight when the link completes can still finish (known limitation). Mandate execution checks status without a lock (not reproduced). |
| V11.1.7 | Partial | Nothing detects refund bursts, limit splitting by one user, replayed-webhook volume per connection, or repeated return-landing inquiries. |
| V11.1.8 | Partial | No rule for rate-limit (429) or authentication-failure spikes, though `paymesh_http_requests_total` carries the status. |
| V12.4.2 | Partial | Uploads pass through a Scan hook (a code extension point) before storage, but no scanner ships with PayMesh and no setting enables one (B-7). Uploads are never executed and no route serves them back; dispute evidence is forwarded only to the provider. |
| V13.1.3 | Partial | Checkout client secrets travel in URLs: the hosted page and payment-link redirect use `?client_secret=`, the public checkout-session endpoints accept `client_secret` as a query parameter, and the payment page uses `?token=`. They are short-lived and session-scoped. |
| V14.1.4 | Partial | docs/operations/known-limitations.md: Helm chart, Compose stack and goreleaser not executed end to end. |
| V14.2.2 | Partial | The Compose stack defaults to development mode with the sandbox on, which the README documents; production refuses the example pepper (C-7 fixed). |
| V14.2.3 | Partial | Provider SDKs load from provider CDNs without SRI; Razorpay/Cashfree/Stripe do not publish SRI, but Adyen's versioned SDK could be pinned and is not (C-11). |
| V14.2.6 | Partial | Adapters run in-process with full privileges; the egress allowlist is cooperative (enforced by the SDK client, not the OS). There is no out-of-process plugin host (C-11). |
| V14.4.2 | Partial | JSON API responses carry no Content-Disposition; compensated by `Content-Security-Policy: default-src 'none'` and `nosniff` (internal/api/middleware.go). |
| V14.5.1 | Partial | 405s are not logged or alerted distinctly. |
| V14.5.3 | Partial | Checkout routes answer `Access-Control-Allow-Origin: *` (any origin, including `null`), by design (IMPLEMENTATION_NOTES §9); no credentials are allowed, so no cookie-bearing cross-origin read is possible. |

## Checklist

### V1 Architecture, Design and Threat Modeling

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V1.1.1 | Secure Software Development Lifecycle | Process | SECURITY.md; CONTRIBUTING.md; docs/security/threat-model.md; this checklist;.github/workflows/ci.yml (golangci-lint with gosec, govulncheck, gitleaks, npm audit, Trivy), nightly.yml (fuzz, scenarios), release.yml (cosign, SBOM, SLSA) | Security activities cover design, build and release. The threat model was brought back in line with the code in this review (D-4, D-9). |
| V1.1.2 | Secure Software Development Lifecycle | Process | docs/security/threat-model.md (STRIDE per asset and boundary, open items); spec ch. 09 §9.3 | The threat model maps threats to tests and was updated with this review. It is reviewed at each phase exit, not per change. |
| V1.1.3 | Secure Software Development Lifecycle | Process | spec §9.5 REQ-SEC-001..010; threat-model.md; TST-SEC-* tests (e.g. internal/vault/testplan_sec_test.go, internal/audit/testplan_sec_test.go) | Security requirements are expressed as REQ/TST ids rather than user stories. |
| V1.1.4 | Secure Software Development Lifecycle | Pass | docs/security/threat-model.md (assets), (trust boundaries TB1-TB10 with diagram) |  |
| V1.1.5 | Secure Software Development Lifecycle | Pass | threat-model.md; docs/dev/IMPLEMENTATION_NOTES.md §2; docs/adr/0001-0005 | High-level architecture and remote services (providers, Vault Transit, merchant webhooks) are analysed. |
| V1.1.6 | Secure Software Development Lifecycle | Pass | internal/httpx/httpx.go Require/RequireReauth/Error; internal/vault; internal/auth/rbac.go; internal/auth/invitations.go | Identity management stays inside the tenant: invitations are bound to one membership and never change another tenant's account (D-1, D-2 fixed). |
| V1.1.7 | Secure Software Development Lifecycle | Process | CONTRIBUTING.md; SECURITY.md; docs/adr/0005-handwritten-pgx-queries.md; golangci depguard/gosec (ci.yml) |  |
| V1.2.1 | Authentication Architecture | Pass | deploy/compose (owner role for migrations, `paymesh_app` for the application: deploy/compose/postgres/paymesh-app-role.sh); Helm and systemd separate migration DSNs; `paymesh doctor` role checks (cmd/paymesh/doctor.go); TestDoctorDatabaseRoleChecks; docs/operations/database-roles.md | The application connects with a least-privilege role that has no CREATE, no BYPASSRLS and no rights to alter the audit tables. Doctor fails on a superuser or BYPASSRLS role; `serve` logs it at startup but still starts (D-5, A-3). |
| V1.2.2 | Authentication Architecture | Pass | database roles (see V1.2.1); internal/config/security.go (Vault Transit address must be https unless loopback); TestVaultTransitAddressNeedsHTTPS | Components authenticate with least-privilege accounts; Vault Transit is reached over HTTPS (D-5, D-6). |
| V1.2.3 | Authentication Architecture | Pass | internal/auth/users.go (argon2id), internal/auth/keys.go (HMAC API key verifier, hmac.Equal), session tokens users.go | One auth module for users, sessions and API keys. |
| V1.2.4 | Authentication Architecture | Pass | internal/auth/users.go (one failure counter for password, TOTP, re-auth, password change, MFA enable); internal/auth/invitations.go; TestSecondFactorFailuresLockAccount, TestInvitationOfAnotherTenantCannotTakeOverAccount | Every pathway to an account (login, second factor, re-auth, invitation) uses the same lockout and the same password rules (A-6, D-1 fixed). |
| V1.4.1 | Access Control Architecture | Pass | internal/httpx/httpx.go (server-side scope checks); migrations/0001_init.sql (FORCE RLS with pm_rls_ok) | Enforcement is server-side only. |
| V1.4.4 | Access Control Architecture | Pass | internal/auth/rbac.go + RLS; application role without BYPASSRLS (docs/operations/database-roles.md); TestDoctorDatabaseRoleChecks | One access-control mechanism, and RLS now applies in the shipped deployments (D-1, D-2, D-5 fixed). |
| V1.4.5 | Access Control Architecture | Pass | internal/auth/rbac.go scopes; internal/api/customers.go showPII requires customers:read_pii | Feature-based permissions (read_pii, refunds, admin). |
| V1.5.1 | Input and Output Architecture | Pass | internal/httpx/httpx.go DecodeBytes (unknown fields refused, `\u0000` refused); TestDecodeBytesRejectsNUL; FuzzDecodeBytes | NUL in a JSON string is refused with 400 invalid_request before it reaches PostgreSQL (D-7, B-6). |
| V1.5.2 | Input and Output Architecture | Pass | internal/httpx/httpx.go (encoding/json into typed structs, unknown fields rejected) | No native/gob deserialisation of client data. |
| V1.5.3 | Input and Output Architecture | Pass | internal/httpx/httpx.go; domain validation in internal/payments/create.go, internal/customers/customers.go |  |
| V1.5.4 | Input and Output Architecture | Pass | html/template in internal/checkout/pages.go and internal/api/sandbox.go; React escaping in web/dashboard; pgx parameters (ADR 0005) |  |
| V1.6.1 | Cryptographic Architecture | Partial | docs/security/threat-model.md (key hierarchy and rotation); internal/config/security.go published-pepper denylist | KEK, DEK, lookup and audit keys have a defined lifecycle. The secret pepper has none: changing it invalidates API keys, peppered dashboard passwords, page and CSRF tokens and blocklist hashes, and there is no dual-pepper path. |
| V1.6.2 | Cryptographic Architecture | Pass | internal/vault (key file 0400/0600, Vault Transit over HTTPS); internal/config/security.go; TestProductionRefusesPublishedPepper, TestPublishedPeppersAreDenied | Production refuses the peppers published in the repository and a plain-HTTP Vault address (C-7, D-6). The pepper itself is an environment secret, which the configuration reference tells operators to take from a secret store. |
| V1.6.3 | Cryptographic Architecture | Partial | internal/vault RotateDEK, ReencryptFields, DestroyRetired, RewrapAll; `paymesh keys rotate-dek`, `rewrap`, `reindex-lookups` | KEK, DEK, lookup and audit keys are replaceable online. The pepper is not (see V1.6.1). |
| V1.6.4 | Cryptographic Architecture | Pass | web/dashboard/src/lib/session.tsx (CSRF only in memory); publishable keys only in checkout.js; checkout client secret is a per-session capability (internal/checkout/session.go) |  |
| V1.7.1 | Errors, Logging and Auditing Architecture | Pass | cmd/paymesh/common.go (single slog JSON handler, UTC ts); internal/api/middleware.go observe |  |
| V1.7.2 | Errors, Logging and Auditing Architecture | Process | Logs go to stderr as JSON for an external collector (common.go); deploy/caddy/Caddyfile stdout JSON | No log shipping is configured in the repo (compose observability has only Prometheus/Grafana). The operator is responsible. |
| V1.8.1 | Data Protection and Privacy Architecture | Pass | docs/dev/IMPLEMENTATION_NOTES.md §10.14 (personal data and its copies); spec §9.6 | Derived copies are classified and protected: idempotency responses are encrypted, blocklist identifiers are HMACs with a mask, client secrets are not stored in replays (D-3, D-10). |
| V1.8.2 | Data Protection and Privacy Architecture | Pass | idempotency_records.response_enc (vault EncryptField); blocklist_entries.value_hash; TestSealedReplay, TestBlocklistHashMatchingBackfillAndErasure | Every copy now has the protection of its source. |
| V1.9.1 | Communications Architecture | Partial | proxy configs (TLS, HSTS); docs/operations/database-roles.md (TLS to PostgreSQL); `paymesh doctor` database TLS check; TestDatabaseTLSProblem | A remote database without certificate verification is a doctor warning and a startup warning in production, not refused (C-10). Compose keeps `sslmode=disable` on its private bridge network. |
| V1.9.2 | Communications Architecture | Partial | see V1.9.1 | `sslmode=verify-full` is documented and checked by doctor, but `require` is still accepted (C-10). |
| V1.10.1 | Malicious Software Architecture | Process | git; CI on pull requests (.github/workflows/ci.yml) | No CODEOWNERS or branch-protection config in the repo. |
| V1.11.1 | Business Logic Architecture | Pass | docs/dev/IMPLEMENTATION_NOTES.md; docs/adr/0001-0005; threat-model.md |  |
| V1.11.2 | Business Logic Architecture | Pass | internal/audit/audit.go (advisory lock on chain); internal/vault/rotation_race_test.go TestDEKRotationWaitsForInFlightWriters; internal/vault/lookup_test.go TestReindexLookupsKeepsConcurrentAnonymisation | Scope checked: vault, audit and idempotency flows. |
| V1.12.2 | Secure File Upload Architecture | Pass | internal/exports/http.go (Content-Disposition attachment, no-store, nosniff); files encrypted via internal/files |  |
| V1.14.1 | Configuration Architecture | Pass | deploy/helm/paymesh/templates/networkpolicy.yaml; threat-model TB1-TB10 |  |
| V1.14.2 | Configuration Architecture | Pass | .github/workflows/release.yml (cosign keyless, SLSA provenance, SBOM) |  |
| V1.14.3 | Configuration Architecture | Pass | .github/workflows/ci.yml (govulncheck, npm-audit job for web/dashboard, web/checkout and sdks/node, Trivy);.github/dependabot.yml | JavaScript dependencies are audited in CI and Dependabot watches actions, Go modules, npm and Docker (D-9, C-9). |
| V1.14.4 | Configuration Architecture | Pass | ci.yml (image contract: non-root user, health check, entrypoint), trivy |  |
| V1.14.5 | Configuration Architecture | Pass | deploy/docker/Dockerfile (distroless nonroot); deploy/systemd/paymesh-api.service (NoNewPrivileges, ProtectSystem=strict); helm NetworkPolicy | See D-5 for the compose DB role. |
| V1.14.6 | Configuration Architecture | Pass | web/dashboard (React), internal/checkout/assets/page.js (vanilla JS) | No Flash/ActiveX/NSAPI/Java applets. |

### V2 Authentication

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V2.1.1 | Password Security | Pass | internal/auth/users.go (`len([]rune(pw)) < 12` rejected); used by invite accept users.go and password change users.go | Spaces are not collapsed (ASVS allows either). |
| V2.1.2 | Password Security | Pass | internal/auth/policy.go CheckPassword, internal/auth/users.go HashPassword; TestPasswordLengthLimits | Passwords of 12 to 128 characters are accepted (64-character passphrases included); longer ones are refused (A-14). |
| V2.1.3 | Password Security | Pass | users.go Argon2id over the whole input | No truncation. |
| V2.1.4 | Password Security | Pass | users.go (length is the only rule) | Any Unicode accepted. |
| V2.1.5 | Password Security | Pass | authapi.go `POST /v1/auth/password`; users.go; web/dashboard/src/pages/settings/SettingsPage.tsx |  |
| V2.1.6 | Password Security | Pass | users.go (current password verified first) |  |
| V2.1.7 | Password Security | Pass | internal/auth/policy.go CheckPassword (embedded list of common passwords, checked also without trailing digits and symbols and with common substitutions undone); internal/auth/breach.go (optional k-anonymity breach lookup, `PAYMESH_PASSWORD_BREACH_CHECK=hibp`); TestPasswordPolicy, TestHIBPBreachCheck | New passwords are checked against a local list of common passwords always, and against a breached-password service when the operator enables it. The service lookup sends only a 5-character SHA-1 prefix with padding, and fails open with a warning (A-14). |
| V2.1.8 | Password Security | Pass | web/dashboard/src/components/PasswordField.tsx, src/lib/passwordStrength.ts; PasswordField.test.tsx, passwordStrength.test.ts | Change password and invitation acceptance show a strength meter (A-14). |
| V2.1.9 | Password Security | Pass | users.go | No composition rules. |
| V2.1.10 | Password Security | Pass | no rotation/history code |  |
| V2.1.11 | Password Security | Pass | pages/Login.tsx, AcceptInvite.tsx (`autoComplete` set, no paste blocking) |  |
| V2.1.12 | Password Security | Pass | web/dashboard/src/components/PasswordField.tsx (Show/Hide toggle with aria-pressed); PasswordField.test.tsx | Login, re-authentication, change password and invitation acceptance let the user view the password (A-14). |
| V2.2.1 | General Authenticator Security | Pass | internal/auth/users.go; internal/api/authapi.go; TestSecondFactorFailuresLockAccount, TestReauthAndMFAFailuresCountTowardsLockout | Ten failures of any check (password, TOTP at login, re-auth password or code, current password at change, MFA enable code) lock the account for 15 minutes; login is also limited per IP and per address (A-6). |
| V2.2.2 | General Authenticator Security | N/A | no SMS/e-mail authenticators |  |
| V2.2.3 | General Authenticator Security | Fail | audit events for password and MFA changes (internal/api/authapi.go) | PayMesh has no e-mail or other notification channel, so users are not told about security-relevant changes; the changes are audited (A-14, open). |
| V2.3.1 | Authenticator Lifecycle | Partial | invitation token 256-bit, 72 h, single use, bound to one membership (internal/auth/invitations.go); TestStaleInvitationCannotResetActivePassword | Unused invitation tokens of the same tenant are deleted when one is accepted, and a token never resets an active account's password (A-2 fixed). The owner password generated by `init`/`sandbox start` still never expires. |
| V2.3.2 | Authenticator Lifecycle | Fail | TOTP only (internal/auth/users.go) | No WebAuthn or FIDO authenticator (A-14, open). |
| V2.3.3 | Authenticator Lifecycle | N/A | no time-bound authenticators needing renewal |  |
| V2.4.1 | Credential Storage | Pass | internal/auth/users.go Argon2id m=64 MiB, t=3, p=2; TestArgon2idParametersMeetREQSEC004 | REQ-SEC-004 is asserted by a unit test (A-14). |
| V2.4.2 | Credential Storage | Pass | users.go (16-byte crypto/rand salt per hash) |  |
| V2.4.3 | Credential Storage | N/A | PBKDF2 not used |  |
| V2.4.4 | Credential Storage | N/A | bcrypt not used |  |
| V2.4.5 | Credential Storage | Pass | internal/auth/password.go (HMAC-SHA256 under a key derived from PAYMESH_SECRET_PEPPER over the Argon2id output; legacy hashes upgraded at sign-in); TestPepperedPasswordHash, TestLegacyPasswordHashUpgrade, TestPepperUpgradeOnLoginAndPasswordChange, TestPasswordVerificationTimingParity | With a pepper configured, a database dump alone is not enough to test password guesses. Hashes made without a pepper (development) keep the legacy format and are upgraded on the next sign-in once a pepper is set (A-14). |
| V2.5.1 | Credential Recovery | Partial | api/users.go (invite_url returned once to the inviting admin, token in fragment, no-store); idempotency scrubs `invite_url` (IMPLEMENTATION_NOTES §10.8) | PayMesh has no delivery channel; the admin forwards the link. |
| V2.5.2 | Credential Recovery | Pass | no hints / KBA |  |
| V2.5.3 | Credential Recovery | Pass | no recovery flow reveals passwords |  |
| V2.5.4 | Credential Recovery | Pass | cmd/paymesh `init --admin-email` required; serve.go (`admin@localhost` only in `sandbox start`, development mode, random password) |  |
| V2.5.5 | Credential Recovery | Fail | audit events only | No notification when a password or MFA setting changes: there is no notification channel (A-14, open). |
| V2.5.6 | Credential Recovery | N/A | no forgotten-password or recovery path exists | A lost password needs operator DB action. |
| V2.5.7 | Credential Recovery | N/A | MFA cannot be reset or disabled (users.go) | Lost TOTP device needs operator DB action. |
| V2.6.1 | Look-up Secret Verifier | N/A | no look-up secrets (recovery codes) |  |
| V2.6.2 | Look-up Secret Verifier | N/A | no look-up secrets |  |
| V2.6.3 | Look-up Secret Verifier | N/A | no look-up secrets |  |
| V2.7.1 | Out of Band Verifier | N/A | no out-of-band authenticators |  |
| V2.7.2 | Out of Band Verifier | N/A | no OOB |  |
| V2.7.3 | Out of Band Verifier | N/A | no OOB |  |
| V2.7.4 | Out of Band Verifier | N/A | no OOB |  |
| V2.7.5 | Out of Band Verifier | N/A | no OOB |  |
| V2.7.6 | Out of Band Verifier | N/A | no OOB |  |
| V2.8.1 | One Time Verifier | Pass | users.go (30 s step, ±1 step) |  |
| V2.8.2 | One Time Verifier | Pass | TOTP secret sealed with the KEK: internal/vault/global.go SealGlobal, cmd/paymesh/common.go mfaCrypto |  |
| V2.8.3 | One Time Verifier | Pass | users.go RFC 6238 HMAC-SHA1, 160-bit crypto/rand secret; RFC vector in auth_test.go TestPasswordAndTOTP |  |
| V2.8.4 | One Time Verifier | Pass | users.go (steps ≤ mfa_last_step rejected), 329, 463, 534; TestPasswordAndTOTP; black-box replay at login rejected |  |
| V2.8.5 | One Time Verifier | Partial | users.go (replay rejected as an ordinary wrong code) | Reuse is neither logged as such nor notified. |
| V2.8.6 | One Time Verifier | N/A | soft TOTP only | Note: no way to revoke/reset a TOTP factor at all. |
| V2.8.7 | One Time Verifier | N/A | no biometrics |  |
| V2.9.1 | Cryptographic Verifier | N/A | no cryptographic authenticators (API keys are verifier secrets: HMAC-SHA256 with pepper keys.go, constant-time compare keys.go) |  |
| V2.9.2 | Cryptographic Verifier | N/A | no challenge/response authenticators |  |
| V2.9.3 | Cryptographic Verifier | N/A | no cryptographic authenticators |  |
| V2.10.1 | Service Authentication | Pass | application role (docs/operations/database-roles.md); deploy/compose/.env.example (separate owner and application passwords) | The shared superuser account is no longer what PayMesh runs as (A-3, D-5). |
| V2.10.2 | Service Authentication | Pass | Makefile `compose-up` (random owner and application database passwords and pepper in a new.env); deploy/compose/README.md; database port not published | The example passwords are placeholders that `make compose-up` replaces; the manual steps say to replace them. |
| V2.10.3 | Service Authentication | Process | config.go (pepper required in production), cmd/paymesh/ops.go (master key 0400 check), Helm secretKeyRef | Storage of service secrets is the operator's (env/Secret/file). |
| V2.10.4 | Service Authentication | Pass | gitleaks in CI; published peppers refused in production (internal/config/security.go, TestPublishedPeppersAreDenied); `make compose-up` replaces the example pepper | A new example pepper added anywhere in the repository fails TestPublishedPeppersAreDenied until it is in the denylist. |

### V3 Session Management

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V3.1.1 | Fundamental Session Management Security | Pass | session token only in the cookie (authapi.go); invite token in URL fragment (api/users.go) | Checkout `client_secret` in hosted-page URLs is a payment-session secret, not a user session (Referrer-Policy no-referrer, middleware.go). |
| V3.2.1 | Session Binding | Pass | users.go (new token per login) |  |
| V3.2.2 | Session Binding | Pass | users.go (32 random bytes) |  |
| V3.2.3 | Session Binding | Pass | authapi.go HttpOnly cookie; web/dashboard/src/api/client.ts (CSRF token kept in memory) |  |
| V3.2.4 | Session Binding | Pass | crypto/rand (users.go) |  |
| V3.3.1 | Session Termination | Pass | users.go, authapi.go; TestKeysAndSessions ("after logout"); black-box cookie replay after logout → 401 | Logout without the CSRF token only clears the cookie (TestDashboardCSRF, accepted). |
| V3.3.2 | Session Termination | Pass | internal/config/config.go PAYMESH_SESSION_IDLE_TIMEOUT (30 min) and PAYMESH_SESSION_MAX_AGE (12 h); internal/auth/users.go; TestSessionIdleTimeoutAndMaxAge, TestSessionTimeouts | Defaults meet L2 (30 min idle, 12 h absolute). Any authenticated request, including dashboard background refreshes, counts as activity. |
| V3.3.3 | Session Termination | Pass | users.go (password change revokes every other session) | Automatic rather than optional; no reset flow exists. |
| V3.3.4 | Session Termination | Pass | GET /v1/auth/sessions, DELETE /v1/auth/sessions/{id} (internal/api/authapi.go); dashboard Settings > Security > Active sessions; TestListAndRevokeOwnSessions, TestDashboardSessionsListAndRevoke | Users see their active sessions and end any of them; ending another session needs a recent re-authentication (A-9). |
| V3.4.1 | Cookie-based Session Management | Pass | internal/api/authapi.go (Secure when configured or HTTPS); deploy/compose (secure cookie follows the public URL scheme; Caddy is the only trusted proxy); doctor cookie check | Behind Caddy over HTTPS the Compose stack now sets the Secure attribute (A-9). |
| V3.4.2 | Cookie-based Session Management | Pass | authapi.go |  |
| V3.4.3 | Cookie-based Session Management | Pass | authapi.go SameSite=Lax |  |
| V3.4.4 | Cookie-based Session Management | Pass | internal/api/authn.go cookie name; TestSecureSessionCookieUsesHostPrefix | Over HTTPS the cookie is `__Host-paymesh_session` (Secure, Path=/, no Domain). Plain-HTTP development keeps `paymesh_session`, since `__Host-` requires Secure. |
| V3.4.5 | Cookie-based Session Management | N/A | Path=/ (authapi.go) | PayMesh is served on its own host. |
| V3.5.1 | Token-based Session Management | N/A | no OAuth |  |
| V3.5.2 | Token-based Session Management | Pass | dashboard uses sessions; API keys are server-to-server by design (spec 04 §4.1.2) with expiry, rolling, IP allowlist (keys.go) |  |
| V3.5.3 | Token-based Session Management | N/A | no stateless session tokens |  |
| V3.7.1 | Defenses Against Session Management Exploits | Partial | re-auth (10 min) on users, API keys, tenant settings, refunds above threshold, connections; TestSensitiveActionNeedsReauth; internal/auth/rbac.go TenantWideScope | Test keys can no longer manage users or the tenant (A-1). Live secret keys, minted only by owners and admins, still do so without step-up: keys are machine credentials (spec 04 §4.11). |

### V4 Access Control

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V4.1.1 | General Access Control Design | Pass | apikeys.go adminAccess, httpx.Require; TestRBACRouteEnforcement, TestRBACMatrix |  |
| V4.1.2 | General Access Control Design | Pass | internal/auth/rbac.go Principal.Can (tenant-wide scopes); internal/api/apikeys.go; internal/auth/invitations.go; TestTestKeysCannotManageUsersOrTenant, TestInvitationTakeoverAndOwnerRules | Test keys cannot manage users or the tenant, only owners and admins mint secret keys, and invitations cannot set another tenant's user's password (A-1, A-2 fixed). |
| V4.1.3 | General Access Control Design | Pass | internal/auth/rbac.go; internal/api/apikeys.go, users.go, auditapi.go, tenants.go; TestAdminAccessTenantWideScopesNeedLiveKeys, TestInvitationTakeoverAndOwnerRules, TestAuditEventsEnvironmentScope | A-1 (test keys), A-5 (only an owner changes an owner), A-4 (audit list limited to the key's environment) and A-13 (restricted keys refused on GET tenant) are fixed. |
| V4.1.5 | General Access Control Design | Pass | internal/auth/keys.go, internal/api/requestlogs.go (environment predicate in every statement); internal/testdb tenant guard; TestKeyStatementsFilterEnvironmentWithoutRLS, TestTenantGuardRejectsUnscopedStatements | Environment isolation of API keys and request logs no longer depends on RLS: the statements filter on environment themselves, and the test hook rejects statements that omit it (A-3). |
| V4.2.1 | Operation Level Access Control | Pass | TestTenantIsolationTestPlan (TST-TEN-001..009); TestKeyAndRequestLogQueriesFilterEnvironment; TestListEnvironment, TestAuditEventsEnvironmentScope | Cross-tenant and cross-environment reads are refused, including under a database role that bypasses RLS (A-3, A-4 fixed). |
| V4.2.2 | Operation Level Access Control | Pass | internal/api/route.go crossSite and the SameOrigin policy on login, logout and invitation acceptance; X-CSRF-Token on cookie requests; TestCookieRoutesRefuseCrossSite, TestDashboardCSRF | Cookie-issuing endpoints refuse cross-site requests (Sec-Fetch-Site, then Origin) and accept JSON bodies only (A-10, B-3). |
| V4.3.1 | Other Access Control Considerations | Partial | authapi.go TOTP available | MFA is optional; owners/admins cannot be required to use it; no WebAuthn (A-14). |
| V4.3.2 | Other Access Control Considerations | Pass | internal/api/static.go (SPA fallback, missing files with extension → 404); black-box `/.git/config` 404, `/dashboard/.DS_Store` 404, `/dashboard/.git/config` → index.html |  |
| V4.3.3 | Other Access Control Considerations | Partial | step-up re-auth (see V3.7.1); refund_approval_threshold; rolling 24 h refund caps per support user and per API key (internal/payments/refunds.go); TestActorRefundLimitIsRolling24Hours, TestAPIKeyDailyRefundLimit | Refund limits are rolling 24 h totals and cannot be split (A-7 fixed). Four-eyes approval is an Enterprise feature that does not exist yet; API keys are exempt from step-up by design. |

### V5 Validation, Sanitization and Encoding

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V5.1.1 | Input Validation | Pass | internal/api/authn.go (client secret: header preferred, `client_secret` query only as fallback, session id in path must match the secret); internal/checkout/pages.go (hosted form reads `r.PostForm` only, never the query); internal/httpx/httpx.go (`Query.Get` first value); tenant/environment only from headers (authn.go) | Go `encoding/json` keeps the last of duplicate keys and matches keys case-insensitively; the PAN filter (pan.go) sees every key variant, so no bypass was found through duplicates (black-box: `{"ORDER_ID":..,"order_id":..}` → last wins). |
| V5.1.2 | Input Validation | Pass | Every handler decodes into a dedicated request struct with `DisallowUnknownFields` (httpx.go): api/payments.go, connections/handlers.go + 160-165 (environment forced to the caller's), webhooks/endpoints.go, checkout/session.go `CreateSessionParams` (internal `paymentLinkID` unexported); internal fields of payments.CreateParams (create.go) are never JSON-bound. Test TST-PAY-008 (testplan_pay_test.go) |  |
| V5.1.3 | Input Validation | Partial | internal/api/route.go readBody (JSON media type required, 415 otherwise); internal/httpx DecodeBytes; per-field validation in each package; TestAPIBodiesMustBeJSON | Content-Type is enforced and NUL refused (B-2, B-6). Free-text fields (descriptions, names, addresses) still accept any other code point; they are stored and output-encoded, not allow-listed. |
| V5.1.4 | Input Validation | Partial | internal/httpx/httpx.go DecodeBytes; TestDecodeBytesRejectsNUL | NUL is refused everywhere. There is no allowed-character definition for free text. |
| V5.1.5 | Input Validation | Partial | Redirect targets are stored, validated values only: return_url https (or http://localhost in test) (create.go, session.go ValidURL); `/checkout/return` (pages.go → payments/observe.go); provider redirects https-only (pages.go); UPI deep links scheme allow-list (pages.go); simulator link path-only (pages.go); hosted result page shows the return link with a visible 5 s countdown and "Stay on this page" (page.html, page.js) | No per-tenant allow-list of return domains: any tenant or sub-tenant can make the PayMesh domain 303 to any https host via `/checkout/return/{att}` (tenant-controlled, not an anonymous open redirect). |
| V5.2.1 | Sanitization and Sandboxing | N/A | — | No WYSIWYG/HTML input is accepted anywhere. |
| V5.2.2 | Sanitization and Sandboxing | Partial | internal/httpx/httpx.go DecodeBytes; output encoding in hosted pages (html/template) | NUL is refused; other characters in free text are accepted and encoded on output. |
| V5.2.3 | Sanitization and Sandboxing | N/A | docs/operations/known-limitations.md ("PayMesh has no e-mail sender"); checkout/links.go `customer_notify` stored only | No mail system. |
| V5.2.4 | Sanitization and Sandboxing | Pass | No `eval`/`new Function` in Go, web/dashboard/src, web/checkout/src (dom.ts), internal/checkout/assets/page.js (grep); dashboard CSP `script-src 'self'` (api/middleware.go); hosted pages nonce-only (checkout/pages.go) |  |
| V5.2.5 | Sanitization and Sandboxing | Pass | Templates are compile-time constants: checkout/pages.go (embedded `templates/*.html`), api/sandbox.go; no user-supplied template text |  |
| V5.2.6 | Sanitization and Sandboxing | Pass | Webhook URLs: validateURL (webhooks/ssrf.go), every resolved address checked (119-145, 73-107), dial pinned to the checked IP (150-172), no proxy, no redirects (241-262); adapters: manifest egress allow-list (adapters/sdk/transport.go). Tests TestCheckAddr, TestDNSRebindingBlockedAtDial, TestValidateURL; black-box: 127.0.0.1, [::ffff.0.0.1], 169.254.169.254, [::ffff:a9fe:a9fe], 0.0.0.0, [64:ff9b::a9fe:a9fe], localhost, *.localhost, credentials all rejected | IPv4-compatible (`::a.b.c.d`), local-use NAT64 (64:ff9b:1::/48) and Teredo literals are accepted. |
| V5.2.7 | Sanitization and Sandboxing | Pass | Uploaded files are never served back (files/http.go registers POST only); the only SVG is the server-built QR path (checkout/pages.go upiQR, page.html) |  |
| V5.2.8 | Sanitization and Sandboxing | Pass | Only merchant-supplied style input is `ui.theme.primary_color`, restricted to `#RRGGBB` (session.go, validateSession) and re-checked before rendering (pages.go) |  |
| V5.3.1 | Output Encoding and Injection Prevention | Pass | html/template contextual escaping (page.html, sandbox.go simTemplate); React text rendering (only `href` from data is the built-in adapter `docs_url`, AddConnectionWizard.tsx); `encoding/json`; CSV via `encoding/csv` + escapeFormula (exports/objects.go); return URL parameters via `url.Values` (pages.go); Content-Disposition filename server-generated (exports/exports.go, exports/http.go). Test TestPageEscapingAndCSP | Black-box: `"><img onerror>` order_id, `</title><script>` description and a quote-laden return_url rendered escaped. |
| V5.3.2 | Output Encoding and Injection Prevention | Pass | UTF-8 end to end; JSON keeps non-ASCII (httpx.go); `charset=utf-8` on pages; rune-aware masking (customers.go) |  |
| V5.3.3 | Output Encoding and Injection Prevention | Pass | Hosted pages: html/template + CSP `default-src 'none'; script-src 'nonce-…'` (pages.go); simulator: no script (sandbox.go); dashboard: React, no `dangerouslySetInnerHTML`/`innerHTML` (grep of web/dashboard/src), CSP `script-src 'self'`; page.js only textContent/setAttribute and server-built URLs; checkout.js builds DOM with APIs and `safeUrl` (next-actions.ts). Tests TestPageEscapingAndCSP, TestSimulatorTokenAndCSP |  |
| V5.3.4 | Output Encoding and Injection Prevention | Pass | pgx bind parameters everywhere; dynamic SQL only concatenates constant fragments and `$n` placeholders: payments/engine.go, exports/exports.go, disputes/handlers.go, api/requestlogs.go, audit/audit.go, customers/customers.go, analytics group_by/metric allow-lists (analytics/http.go, query.go) | Tenant binding enforced by TST-TEN-003 guard. |
| V5.3.5 | Output Encoding and Injection Prevention | Pass | LIKE input escaped: api/requestlogs.go, audit/audit.go | Info: risk/pgfacts.go uses stored blocklist values as LIKE patterns unescaped (`%`/`_` in a tenant's own email_domain entry widen its own match); no cross-tenant effect. |
| V5.3.6 | Output Encoding and Injection Prevention | Pass | Server JSON via `encoding/json` (httpx.go, exports/encode.go); browsers use JSON.parse/`response.json` (page.js); no JSONP |  |
| V5.3.7 | Output Encoding and Injection Prevention | N/A | — | No LDAP. |
| V5.3.8 | Output Encoding and Injection Prevention | Pass | Only CLI `exec.CommandContext` with fixed binaries and argument vectors, no shell, no request data (cmd/paymesh/backup.go; adapter.go) |  |
| V5.3.9 | Output Encoding and Injection Prevention | Pass | Static files from `embed.FS` with `path.Clean` (api/static.go), checkout assets by map lookup (pages.go); black-box `/dashboard/..%2f..%2fgo.mod` → 404 |  |
| V5.3.10 | Output Encoding and Injection Prevention | N/A | — | No XML/XPath processing (no `encoding/xml` import). |
| V5.4.1 | Memory, String, and Unmanaged Code | Pass | Go (memory-safe); no `unsafe`/cgo in internal/, adapters/, ee/ (grep) |  |
| V5.4.2 | Memory, String, and Unmanaged Code | Pass | All `apierr.New/Invalid/Param` and `fmt` calls use literal format strings (grep) |  |
| V5.4.3 | Memory, String, and Unmanaged Code | Pass | Amount 1…10^15 (adapters/sdk/money.go at HEAD d03b223), integer-only JSON amounts (api/payments.go), limit 1…100 (httpx.go), clock advance bounds (sandbox.go), routing_order bounds (connections/handlers.go) |  |
| V5.5.1 | Deserialization Prevention | Pass | No serialized objects sent to clients; capability tokens are HMACs (sandbox.go, payments/engine.go); client secrets/sessions random and stored hashed (checkout/session.go) |  |
| V5.5.2 | Deserialization Prevention | N/A | — | No XML parser. |
| V5.5.3 | Deserialization Prevention | Pass | Request data only through strict typed JSON decoding (httpx.go); YAML only for operator config, built-in manifests and CLI scenario files |  |
| V5.5.4 | Deserialization Prevention | Pass | page.js `JSON.parse`; checkout.js/dashboard use `JSON.parse`/`response.json`; no eval |  |

### V6 Stored Cryptography

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V6.1.1 | Data Classification | Pass | internal/idempotency (Store.Sealer, response_enc); internal/vault EncryptField; blocklist HMAC (internal/risk/lists.go); TestSealedReplay, TestScrubStoredCheckoutSecret | Stored idempotent responses are encrypted with the tenant DEK, client secrets are dropped from them, and blocklist email/phone/VPA are stored as keyed hashes (D-3, D-10). |
| V6.1.2 | Data Classification | N/A |  | No health data is processed. |
| V6.1.3 | Data Classification | Pass | internal/payments/model.go Details encrypted as details_enc; saved-method tokens via vault; internal/api/api_test.go TestBodyLimitPANAndPanicThroughRoutes (PANs rejected) | Card numbers are never accepted; provider tokens and payment details are encrypted. |
| V6.2.1 | Algorithms | Pass | internal/vault/vault.go (AEAD open, single error); internal/backupcrypt (TestTamperDetected, TestHeaderTamperDetected, TestWrongKey) | No padding modes, so no padding oracle. |
| V6.2.2 | Algorithms | Pass | Go crypto/aes + cipher.NewGCM (vault.go, kek.go), golang.org/x/crypto argon2/hkdf | No custom primitives. backupcrypt composes a STREAM construction from GCM and HKDF; reviewed as sound. |
| V6.2.3 | Algorithms | Pass | vault.go (fresh 96-bit nonce from crypto/rand per seal), vault.go (length-prefixed AAD: tenant, env, object, id, field, key version); internal/vault/testplan_sec_test.go TestCiphertextCopiedToAnotherRowFailsAAD | The KEK wrap AAD is the constant "paymesh-dek-v1", not tenant-bound (info). |
| V6.2.4 | Algorithms | Pass | Versioned field blob (0x01, DEK version), DEK and lookup key versions, backup format paymesh-backup/2, swappable KEK (LocalKEK/TransitKEK) |  |
| V6.2.5 | Algorithms | Pass | AES-256-GCM, HMAC-SHA256 and argon2id throughout | SHA-1 appears only as TOTP HMAC (RFC 6238), which is acceptable. No ECB/CBC/3DES/PKCS#1 v1.5. |
| V6.2.6 | Algorithms | Pass | vault.go and kek.go random nonces; backupcrypt counter nonces (index‖final) | There is no per-DEK message counter. The random-nonce bound (2^32 messages per DEK) is far above realistic volumes, and rotate-dek exists. |
| V6.3.1 | Random Values | Pass | internal/ids/ids.go (crypto/rand with rejection sampling), internal/auth/users.go (160-bit TOTP), newToken (32 bytes) | math/rand/v2 is used only for jitter and trace ids (internal/jobs/jobs.go, internal/webhooks/schedule.go, internal/tracing/tracing.go). |
| V6.3.2 | Random Values | Pass | internal/ids/ids.go (ULID with crypto/rand) | GUIDs are ULIDs, not v4, and never serve as secrets; bearer values use ids.Random/newToken. |
| V6.4.1 | Secret Management | Pass | internal/vault/kek.go (key file permission check), TransitKEK; vault.go PutSecrets, DestroyRetired |  |
| V6.4.2 | Secret Management | Partial | TransitKEK keeps the KEK outside the app; vault.go DEK cache | With LocalKEK the raw KEK is in process memory. Plaintext DEKs are cached for 5 minutes and never zeroed, which is inherent to envelope encryption. |

### V7 Error Handling and Logging

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V7.1.1 | Log Content | Pass | internal/api/middleware.go (path only, no query); adapters/sdk/secret.go Secret.LogValue; deploy/caddy/Caddyfile log filter; deploy/nginx/paymesh.conf `paymesh` log format without query strings; TST-SEC-003 log scan | App logs never contain the query. The shipped proxies drop client secrets, page tokens and contact values from their access logs, and the Authorization, Cookie, PayMesh-Client-Secret and Referer headers (C-11). |
| V7.1.2 | Log Content | Pass | internal/tracing/tracing_test.go TestRedactionDropsDisallowedKeys; internal/routing/evaluate.go (personal fields json:"-"); middleware.go | No PII observed in server.log during black-box runs. |
| V7.1.3 | Log Content | Pass | internal/api/authapi.go, internal/auth/users.go (user.login_failed, user.locked, user.reauth_failed, user.mfa_failed, user.session_revoked); customer.pii_read; TestAuthenticationFailuresAreAudited, TestCustomerPIIReadsAreAudited | Failed logins, lockouts, failed second factors and unmasked PII reads are audited with account context (D-8). An unknown address is recorded as an HMAC. |
| V7.1.4 | Log Content | Pass | common.go (UTC ts), request_id, route, status, ip on each line (server.log); request_logs rows with user_id/api_key_id for /v1 (middleware.go observe) | Access-log lines carry actor_type but not the actor id; request_logs carries it for 7 days. |
| V7.2.1 | Log Processing | Pass | see V7.1.3 | Authentication decisions, successful and failed, are audited (D-8). |
| V7.2.2 | Log Processing | Partial | 403 responses appear in the access log with error_code (middleware.go) | Access-control failures are logged without the actor id and are not in the audit log. |
| V7.3.1 | Log Protection | Pass | cmd/paymesh/common.go slog.NewJSONHandler (escapes CR/LF and control characters) | Verified: GET /v1/x%0d%0a{"level":"ERROR"} is logged as one line with \r\n escaped |
| V7.3.3 | Log Protection | Pass | internal/audit (per-row HMAC under a KEK-wrapped audit key, gap detection, anchors); `paymesh audit anchor`, `paymesh audit verify --anchor`, hourly audit.anchor job; TestAuditRewriteWithRehashDetected, TestAuditTailDeletionDetectedByAnchor, TestAuditGapsNeedABrokenLink, TestAuditKeyLoss | A rewritten or re-chained row fails its MAC. Deleting the newest rows is detected against an anchor kept outside the database, so detection is bounded by the anchor interval (D-4). |
| V7.3.4 | Log Protection | Pass | common.go (ts in UTC); cmd/paymesh/ops.go (doctor clock-skew check against the DB) | API created_at is rendered in the server's local zone (+05); that is not a log issue (info). |
| V7.4.1 | Error Handling | Pass | internal/api/middleware.go recoverer (generic 500 + request_id); internal/httpx/httpx.go (5xx generic, provider RawCode stripped) |  |
| V7.4.2 | Error Handling | Pass | internal/httpx/httpx.go Error (SQLSTATE 22021/22P05 → 400); TestErrorMapsUnstorableText | Text PostgreSQL cannot store is a 400 invalid_request, not a retryable 500 (D-7). |
| V7.4.3 | Error Handling | Pass | middleware.go recoverer; internal/jobs/jobs.go; internal/webhooks/deliver.go; internal/api/api_test.go TestBodyLimitPANAndPanicThroughRoutes |  |

### V8 Data Protection

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V8.1.1 | General Data Protection | Pass | internal/httpx/httpx.go (no-store on JSON); internal/checkout/pages.go (no-store on pages); immutable only for hashed assets |  |
| V8.1.2 | General Data Protection | Pass | internal/idempotency response_enc; customers.ScrubStoredResponses on erasure; TestSealedReplay, TestCustomerErasureRemovesPersonalDataEverywhere | The server-side response cache is encrypted and scrubbed on erasure (D-3). |
| V8.1.3 | General Data Protection | Pass | Checkout uses one client secret (header PayMesh-Client-Secret or form field, pages.go); dashboard uses cookie + CSRF header only |  |
| V8.1.4 | General Data Protection | Partial | internal/ratelimit (shared/configurable limits); deploy/compose/observability/prometheus/alerts.yml | There are no alerts on 401/403/429 spikes or abnormal request volume per IP or user. |
| V8.2.1 | Client-side Data Protection | Pass | as V8.1.1; dashboard index no-cache with no sensitive data |  |
| V8.2.2 | Client-side Data Protection | Partial | internal/checkout/assets/page.js stores the checkout client secret in sessionStorage (`pm_cs:<session>`); dashboard stores nothing (web/dashboard/src/pages/pages.test.tsx) | The client secret is a bearer for that checkout session and readable by any script on the origin. |
| V8.2.3 | Client-side Data Protection | Pass | web/dashboard/src/lib/session.tsx (query and mutation caches cleared on logout or anonymous) |  |
| V8.3.1 | Sensitive Private Data | Partial | Referrer-Policy `no-referrer`; app and proxy access logs without these query values (see V7.1.1) | Checkout client secrets and payment-page tokens still travel in query strings, so they stay in browser history (see V13.1.3). |
| V8.3.2 | Sensitive Private Data | Pass | DELETE /v1/customers/{id}: customers.Erase + payments.EraseCustomerData (internal/customers/erase.go, internal/payments/erase.go); exports (internal/exports); TestCustomerErasureRemovesPersonalDataEverywhere, TestEraseCustomerDataInBatches | Erasure covers the customer, payment details, checkout sessions, mandates, stored responses, request-log IPs and blocklist display values (D-3). Exceptions are listed in known-limitations (dispute evidence, exports until expiry, provider-side data). |
| V8.3.3 | Sensitive Private Data | Process | spec §9.6 | PayMesh acts as processor; notice and consent are the merchant's job. The hosted pages show no privacy notice or link. |
| V8.3.4 | Sensitive Private Data | Pass | docs/dev/IMPLEMENTATION_NOTES.md §10.14; spec §9.6 | Derived copies of personal data are identified with their protection and erasure rule. |
| V8.3.5 | Sensitive Private Data | Pass | customer.pii_read audit event (internal/api/customers.go); TestCustomerPIIReadsAreAudited | Unmasked PII reads are audited in the same transaction and fail closed (D-8). |
| V8.3.6 | Sensitive Private Data | Partial | adapters/sdk/secret.go Secret.Close zeroes | The DEK cache (internal/vault/vault.go) and LocalKEK bytes are never zeroed; Go GC limits what is possible. |
| V8.3.7 | Sensitive Private Data | Pass | AES-256-GCM (vault.go); TestCiphertextCopiedToAnotherRowFailsAAD; backupcrypt TestTamperDetected |  |
| V8.3.8 | Sensitive Private Data | Partial | retention.go (request logs, sandbox webhooks, unpaid checkout sessions after 30 days); idempotency.Purge; erasure on request | Customer records are kept until the merchant erases them; there is no automatic age-based purge of customers or payment details. |

### V9 Communication

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V9.1.1 | Client Communication Security | Partial | internal/config/config.go (production refuses an http public URL); deploy/nginx/paymesh.conf (80 -> 443 redirect); deploy/caddy/Caddyfile (automatic HTTPS); internal/api/middleware.go (HSTS when served over https) | The app listener is plain HTTP by design (TLS at the proxy). Helm `ingress.tls: []` by default (deploy/helm/paymesh/values.yaml), so a Helm install serves plain HTTP unless the operator adds TLS. Compose defaults to http://localhost (development). |
| V9.1.2 | Client Communication Security | Partial | deploy/nginx/paymesh.conf (ECDHE + AEAD only, Mozilla intermediate); Caddy defaults | Configuration review only: no TLS scanner was available or run. Helm ingress ciphers depend on the operator's controller. |
| V9.1.3 | Client Communication Security | Pass | deploy/nginx/paymesh.conf `ssl_protocols TLSv1.2 TLSv1.3`; Caddy default TLS 1.2+; outbound clients `MinVersion: tls.VersionTLS12` internal/webhooks/ssrf.go, adapters/sdk/transport.go |  |
| V9.2.1 | Server Communication Security | Partial | no InsecureSkipVerify anywhere; provider and webhook clients use system roots; database TLS check in doctor (TestDatabaseTLSProblem) | Outbound HTTPS is verified. Database connections with `sslmode=require` are accepted with a warning (C-10). |
| V9.2.2 | Server Communication Security | Partial | live merchant webhooks https only; provider base URLs https; Vault address https (TestVaultTransitAddressNeedsHTTPS) | Plaintext remains possible for the database (warned), the OTLP exporter (`http://` accepted) and the app listener behind the proxy. |
| V9.2.3 | Server Communication Security | Partial | provider calls over verified TLS; merchant webhooks HMAC-signed; doctor database TLS check | Database connections are server-authenticated only with `verify-full`/`verify-ca`; other modes are warned about (C-10). |
| V9.2.4 | Server Communication Security | Partial | deploy/nginx/paymesh.conf `ssl_stapling on` + `ssl_stapling_verify on`; Caddy staples OCSP by default | Go outbound clients (providers, merchant webhooks, OTLP) do no revocation checking (crypto/tls has none). |

### V10 Malicious Code

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V10.2.1 | Malicious Code Search | Pass | `PAYMESH_TELEMETRY` is parsed (internal/config/config.go) but nothing reads `Config.Telemetry` (grep over internal/, cmd/, ee/); compose pins it off (docker-compose.yml `PAYMESH_TELEMETRY: "off"`); OTLP export only when `PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT` is set | No phone-home code found. |
| V10.2.2 | Malicious Code Search | N/A | Server application; hosted pages send `Permissions-Policy: camera=, microphone=, geolocation=, payment=` (internal/checkout/pages.go, observed on /checkout and /pay responses) | No device permissions requested. |
| V10.3.1 | Application Integrity | N/A | No auto-update feature in the binary, dashboard or SDKs (grep) | Releases are cosign-signed for operators (.github/workflows/release.yml,.goreleaser.yaml). |
| V10.3.2 | Application Integrity | Partial | cosign keyless signatures + SLSA provenance; actions pinned by SHA; hosted pages load no third-party code (nonce CSP) | checkout.js loads provider SDKs from provider CDNs without SRI; no adapter sets `script_integrity` (C-11). There is no plugin host, so plugin signing does not apply yet. |
| V10.3.3 | Application Integrity | Process | No runtime dependency on DNS names other than provider API hosts and the operator's own domain; error responses link `doc_url` to docs.paymesh.dev (observed) | No documented process in the repo for monitoring expiry/ownership of paymesh.dev or ghcr.io/paymesh names; organisational. |

### V11 Business Logic

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V11.1.1 | Business Logic Security | Pass | State machines: internal/statemachine/attempt.go (ApplyAttempt), capture only from `authorized` (internal/payments/ops.go), review only from `requires_review` (ops.go), refunds only from `succeeded` (internal/payments/refunds.go), checkout pay only on an open, unexpired session (internal/checkout/public.go); tests TestDuplicateAndOutOfOrderWebhooks, TestLateSuccessAfterFailure (internal/payments/webhook_engine_test.go) | No API lets a client set a payment or attempt status directly. |
| V11.1.2 | Business Logic Security | Pass | internal/api/policy.go publicLimits, internal/api/ratelimit.go publicLimit; login limiter; TestPublicPageLimits | Public pages are paced per IP (a /64 for IPv6) and per object: payment-link sessions, return landings, hosted page loads and status polls (C-4, C-5, B-4, B-5). |
| V11.1.3 | Business Logic Security | Pass | internal/payments/refunds.go rolling 24 h caps under an advisory lock per actor; TestActorRefundLimitIsRolling24Hours, TestActorRefundLimitParallelAcrossPayments, TestAPIKeyDailyRefundLimit | Support users' `refund_limit` and API keys' `daily_refund_limit` are rolling 24 h totals per currency and environment; splitting no longer helps (C-3). |
| V11.1.4 | Business Logic Security | Pass | public page limits (TestPublicPageLimits); webhook tombstones and signed-only dedupe (TestInboundReplayIsDeduplicated); body read deadline (TestSlowBodyIsCutOff); return landing skips terminal attempts (TestReturnLandingRunsInquiryWithoutWebhook) | C-1, C-4, C-5 and C-8 are fixed. |
| V11.1.5 | Business Logic Security | Pass | see V11.1.3, V11.1.4; TestSameStateWebhookKeepsProviderIDs, TestWebhookSuccessWithoutProviderIDIsInquired | The threat-model mitigations that were missing now exist: signed-only dedupe with tombstones (C-1), provider IDs never overwritten by a callback (C-2), daily refund limits (C-3), throttled inquiries (C-4). |
| V11.1.6 | Business Logic Security | Partial | refund reservation under SELECT... FOR UPDATE + CHECK; TestConcurrentRefundsNeverExceedCaptured; TestPaymentLinkMaxUsesClosesEarlierSessions | When a link reaches `max_uses` its other open sessions are expired and Pay is refused on a used-up or inactive link (C-5). Payments already in flight when the link completes can still finish (known limitation). Mandate execution checks status without a lock (not reproduced). |
| V11.1.7 | Business Logic Security | Partial | Alerts: PayMeshInboundWebhookInvalidSignatures, PayMeshUnknownOutcomesHigh, PayMeshReconciliationDiscrepancies (deploy/compose/observability/prometheus/alerts.yml); `payment.duplicate_detected` events | Nothing detects refund bursts, limit splitting by one user, replayed-webhook volume per connection, or repeated return-landing inquiries. |
| V11.1.8 | Business Logic Security | Partial | Prometheus rules are operator-configurable (alerts.yml; Helm `prometheusRule`) | No rule for rate-limit (429) or authentication-failure spikes, though `paymesh_http_requests_total` carries the status. |

### V12 Files and Resources

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V12.1.1 | File Upload | Pass | Uploads 1 MiB (files/files.go; files/http.go), API bodies 256 KiB (httpx.go), `/hooks` 1 MiB, non-API 64 KiB (api/policy.go). Test TestUploadHandler (413); black-box 1.1 MB upload → 413 |  |
| V12.1.2 | File Upload | N/A | recon/csv.go ParseCSV (UTF-8 CSV only) | No archive/compressed uploads; backup restore is an operator CLI. |
| V12.1.3 | File Upload | Pass | internal/files/files.go checkQuota (DefaultQuotaFiles 50 000, DefaultQuotaBytes 5 GiB per tenant environment); TestUploadHandler | Over quota an upload gets 413 payload_too_large (B-7). |
| V12.2.1 | File Integrity | Pass | internal/files/http.go contentTypeFor (content sniffing); TestUploadHandler | Dispute evidence must sniff as PDF, PNG or JPEG; reports must be text and are stored as text/csv. The client-declared type is ignored (B-7). |
| V12.3.1 | File Execution | Pass | `sanitizeFilename` keeps the base name, strips control chars, informational only; content stored in PostgreSQL chunks (files/http.go; TestSanitizeFilename); black-box `filename=../../etc/passwd` → `passwd` |  |
| V12.3.2 | File Execution | Pass | Same; filenames never reach the filesystem |  |
| V12.3.3 | File Execution | Pass | No fetch of remote resources from file metadata |  |
| V12.3.4 | File Execution | Pass | Export download: server-generated filename (exports/exports.go), `Content-Disposition: attachment`, explicit Content-Type, nosniff (exports/http.go); JSON API responses `application/json` + nosniff, no JSONP |  |
| V12.3.5 | File Execution | Pass | No OS command uses file metadata (only CLI pg_dump/pg_restore with operator paths) |  |
| V12.3.6 | File Execution | Pass | PayMesh pages run only same-origin or nonce'd scripts (middleware.go, pages.go); no CDN; Go and npm dependencies pinned (go.sum, package-lock.json) | checkout.js on merchant pages loads provider SDKs from fixed provider origins, SRI only when supplied (web/checkout/src/provider-sdk.ts), by provider design. |
| V12.4.1 | File Storage | Pass | Uploads stored encrypted in PostgreSQL (files/files.go; IMPLEMENTATION_NOTES §10.9), never under the served `embed.FS` |  |
| V12.4.2 | File Storage | Partial | internal/files/files.go Service.Scan hook; type allow-list by content | Uploads pass through a Scan hook (a code extension point) before storage, but no scanner ships with PayMesh and no setting enables one (B-7). Uploads are never executed and no route serves them back; dispute evidence is forwarded only to the provider. |
| V12.5.1 | File Download | Pass | Only files present in the embedded build are served; missing files with an extension → 404 (api/static.go); dist holds no backup/temp/map files | `/dashboard/.gitkeep` (empty) is served; harmless. |
| V12.5.2 | File Download | Pass | No route serves uploaded files (files/http.go); exports are attachments with nosniff |  |
| V12.6.1 | SSRF Protection | Pass | Adapter egress allow-list per manifest (adapters/sdk/transport.go, HostAllowed); webhook destinations limited to public addresses, metadata always blocked, DNS pinned, no redirects/proxy (webhooks/ssrf.go); other outbound targets are operator-configured only (tracing/export.go, vault/kek.go) | See Not confirmed for IPv6-embedded literals. |

### V13 API and Web Service

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V13.1.1 | Generic Web Service Security | Pass | One URL parser (net/url) for validation and dialling; the dialer re-resolves and re-checks the same host (webhooks/ssrf.go); adapter allow-list checks the outgoing request's own `URL.Hostname` (transport.go) |  |
| V13.1.3 | Generic Web Service Security | Partial | App logs and request logs record the path only; the shipped proxies drop the values from access logs; Referrer-Policy `no-referrer` plus `<meta name="referrer">` | Checkout client secrets travel in URLs: the hosted page and payment-link redirect use `?client_secret=`, the public checkout-session endpoints accept `client_secret` as a query parameter, and the payment page uses `?token=`. They are short-lived and session-scoped. |
| V13.1.4 | Generic Web Service Security | Pass | internal/api/idem.go (checkout principals use the key namespace `cs:<session>:`); TestCheckoutIdempotencyNamespace | Anonymous checkout callers can no longer squat on or probe the merchant's Idempotency-Keys (B-1). |
| V13.1.5 | Generic Web Service Security | Pass | internal/api/route.go readBody; TestAPIBodiesMustBeJSON, TestCookieRoutesRefuseCrossSite, TestFindPAN | Non-JSON bodies are refused with 415 and the card-number filter scans every body (B-2); cookie routes refuse cross-site requests (B-3). |
| V13.2.1 | RESTful Web Service | Pass | Method-specific ServeMux patterns; others get 405 + Allow in the JSON envelope (api/server.go); TRACE → 405. Test TestUnknownRouteAndWrongMethodUseEnvelope; role/scope per method: TestRBACRouteEnforcement |  |
| V13.2.2 | RESTful Web Service | Pass | Strict typed decoding (unknown fields, trailing data rejected; httpx.go) followed by explicit validators before use; TST-PAY-008 | No runtime validation against the OpenAPI JSON Schema; duplicate/case-variant keys accepted by Go's decoder. |
| V13.2.3 | RESTful Web Service | Pass | internal/api/route.go crossSite; SameOrigin policy; TestCookieRoutesRefuseCrossSite | Login, logout and invitation acceptance refuse cross-site requests and non-JSON bodies, so a cross-site form cannot set or clear the session (B-3). |
| V13.2.5 | RESTful Web Service | Pass | internal/api/route.go readBody (415 unsupported_media_type); TestAPIBodiesMustBeJSON | A non-empty API body must be application/json (B-2). |
| V13.2.6 | RESTful Web Service | Pass | TLS 1.2+ at the proxy (deploy/nginx/paymesh.conf ssl_protocols; Caddy default), HSTS (middleware.go, pages.go); outbound webhooks HMAC-SHA256 over timestamp+body (webhooks/sign.go); inbound provider signatures verified before processing (webhooks/inbound.go); adapter TLS ≥ 1.2 (sdk/transport.go) |  |
| V13.3.1 | SOAP Web Service | N/A | — | No SOAP. |
| V13.3.2 | SOAP Web Service | N/A | — | No SOAP. |
| V13.4.1 | GraphQL | N/A | — | No GraphQL. |
| V13.4.2 | GraphQL | N/A | — | No GraphQL. |

### V14 Configuration

| Requirement | Section | Status | Evidence | Notes |
|---|---|---|---|---|
| V14.1.1 | Build and Deploy | Pass | .github/workflows/ci.yml, release.yml, nightly.yml;.goreleaser.yaml; deploy/docker/Dockerfile multi-stage build |  |
| V14.1.2 | Build and Deploy | N/A | Go with `CGO_ENABLED=0` (Dockerfile build stage,.goreleaser.yaml builds.env); `go vet` and gosec in CI (ci.yml) | Memory-safe language; gosec G115 (integer conversion) is excluded from the failing run. |
| V14.1.3 | Build and Deploy | Pass | distroless non-root image; Compose read_only, cap_drop, no-new-privileges, application role; Helm securityContext and blocked ingress paths; systemd sandboxing; `paymesh doctor` | The hardening gaps found (C-6 metrics, C-7 pepper, C-8 body deadline, C-11 proxy headers) are fixed; DB TLS is warned (C-10). Compose still defaults to development mode with the sandbox on, as documented. |
| V14.1.4 | Build and Deploy | Partial | deploy/helm, deploy/compose, deploy/systemd; docs/operations/backup-restore.md and runbooks; `paymesh doctor` | docs/operations/known-limitations.md: Helm chart, Compose stack and goreleaser not executed end to end. |
| V14.2.1 | Dependency | Pass | govulncheck, npm-audit job, Trivy, Dependabot (.github/dependabot.yml) | Go, JavaScript and image dependencies are checked on every PR (C-9, D-9). |
| V14.2.2 | Dependency | Partial | deploy/compose/.env.example, deploy/compose/README.md; production refuses published peppers (TestProductionRefusesPublishedPepper) | The Compose stack defaults to development mode with the sandbox on, which the README documents; production refuses the example pepper (C-7 fixed). |
| V14.2.3 | Dependency | Partial | Dashboard, hosted pages and checkout.js are self-hosted (CSP `'self'`/nonce; no external assets observed) | Provider SDKs load from provider CDNs without SRI; Razorpay/Cashfree/Stripe do not publish SRI, but Adyen's versioned SDK could be pinned and is not (C-11). |
| V14.2.4 | Dependency | Pass | every GitHub Action pinned by commit SHA (slsa-github-generator by tag, as its documentation requires); Dockerfile base images pinned by digest | Compose service images (postgres, caddy, observability) are still pinned by tag only. |
| V14.2.5 | Dependency | Pass | CycloneDX SBOM per archive (.goreleaser.yaml) and signed SBOM attestation for the image (release.yml "CycloneDX SBOM attestation") |  |
| V14.2.6 | Dependency | Partial | adapters use the core HTTP client with a per-manifest egress allowlist and no redirects; depguard module boundaries; Helm NetworkPolicy | Adapters run in-process with full privileges; the egress allowlist is cooperative (enforced by the SDK client, not the OS). There is no out-of-process plugin host (C-11). |
| V14.3.2 | Unintended Security Disclosure | Pass | No pprof/expvar/debug routes (grep); production is the default mode (internal/config/config.go); /health/details requires an administrator (observed 401); debug logging opt-in |  |
| V14.3.3 | Unintended Security Disclosure | Pass | No `Server`, `X-Powered-By` or version headers on /, /help, /dashboard, /v1 (200/401/404), /checkout.js, /health/*, /metrics, hosted pages, simulator, 404s, redirects (curl dumps); Caddy `-Server`, nginx `server_tokens off` | Version is returned only by admin-only /health/details. |
| V14.4.1 | HTTP Security Headers | Pass | `application/json; charset=utf-8`, `text/html; charset=utf-8`, `text/javascript; charset=utf-8`, `text/plain;...; charset=utf-8`, `application/pdf` observed across response types; bodiless responses (204, empty 200 webhook ack) carry none |  |
| V14.4.2 | HTTP Security Headers | Partial | Exports download sets `Content-Disposition: attachment` (internal/exports/http.go) | JSON API responses carry no Content-Disposition; compensated by `Content-Security-Policy: default-src 'none'` and `nosniff` (internal/api/middleware.go). |
| V14.4.3 | HTTP Security Headers | Pass | API `default-src 'none'`, dashboard script-src 'self' without inline scripts, hosted pages nonce CSP (middleware.go, checkout/pages.go); test TestSecurityHeadersAndRequestID | Dashboard allows `style-src 'unsafe-inline'`. |
| V14.4.4 | HTTP Security Headers | Pass | `X-Content-Type-Options: nosniff` on every response observed (middleware.go) |  |
| V14.4.5 | HTTP Security Headers | Pass | internal/checkout/pages.go; internal/api/middleware.go | Hosted pages send `max-age=63072000; includeSubDomains` (C-11). |
| V14.4.6 | HTTP Security Headers | Pass | internal/api/middleware.go (`no-referrer`); deploy/caddy/Caddyfile and deploy/nginx/paymesh.conf add a header only when PayMesh did not | The proxies no longer override the app's Referrer-Policy (C-11). |
| V14.4.7 | HTTP Security Headers | Pass | `frame-ancestors 'none'` + `X-Frame-Options: DENY` on every response observed |  |
| V14.5.1 | HTTP Request Header Validation | Partial | Unregistered methods get 405 with `Allow` (TRACE/PUT/DELETE/PATCH on /v1/payments, TRACE /, POST /dashboard/, GET /hooks/...); OPTIONS answered only on CORS routes | 405s are not logged or alerted distinctly. |
| V14.5.2 | HTTP Request Header Validation | Pass | internal/api/sandbox.go (simulator: Origin next to an HMAC form token); internal/api/route.go crossSite (login, logout, invitation acceptance: Sec-Fetch-Site, then Origin, next to the JSON-only body rule); dashboard X-CSRF-Token (TestDashboardCSRF) | Origin and Sec-Fetch-Site are used only as a defence against cross-site requests from browsers, never as authentication or authorisation; each use sits next to another control. |
| V14.5.3 | HTTP Request Header Validation | Partial | CORS only on checkout client-secret routes (internal/api/policy.go); merchant API preflight -> 405, no ACAO | Checkout routes answer `Access-Control-Allow-Origin: *` (any origin, including `null`), by design (IMPLEMENTATION_NOTES §9); no credentials are allowed, so no cookie-bearing cross-origin read is possible. |
| V14.5.4 | HTTP Request Header Validation | Pass | X-Forwarded-For / X-Forwarded-Proto honoured only from PAYMESH_TRUSTED_PROXIES (internal/api/middleware.go) |  |
