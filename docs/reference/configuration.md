# Configuration reference

PayMesh is configured with environment variables, an optional `paymesh.yaml` file, or both
(spec 15 §15.3).

## Rules

1. **Environment overrides file.** If a setting is in `paymesh.yaml` and in the environment, the
   environment variable wins. Use the file for stable settings and the environment for secrets and
   per-deployment values.
2. **Fail closed.** The process validates the whole configuration at startup and exits non-zero
   with a clear message if anything is missing or invalid. It does not start with partial
   configuration. Examples: missing `PAYMESH_DATABASE_URL` or `PAYMESH_PUBLIC_BASE_URL`, an
   unreadable master key file (TST-SEC-005), `PAYMESH_IDEMPOTENCY_RETENTION` below `168h`, an
   unknown `PAYMESH_KEK_PROVIDER`, a malformed CIDR in `PAYMESH_TRUSTED_PROXIES`.
3. **Durations** use Go syntax: `90s`, `15m`, `720h`. **Booleans** are `true` / `false`.
4. **Secrets** (`PAYMESH_DATABASE_URL` with a password, `PAYMESH_MASTER_KEY`,
   `PAYMESH_SECRET_PEPPER`, `PAYMESH_SECRET_PEPPER_PREVIOUS`, `PAYMESH_VAULT_TOKEN`,
   `PAYMESH_METRICS_TOKEN`, `PAYMESH_SMTP_PASSWORD`) should come from a
   secret store (Docker secret, Kubernetes Secret, systemd `EnvironmentFile` with mode 0600).
   They are never logged.
5. `paymesh doctor` checks that the configuration loads, that `PAYMESH_PUBLIC_BASE_URL` uses
   `https` (a failure in `production`, a warning otherwise), that `PAYMESH_SECRET_PEPPER` is not
   an example value published in this repository and that `PAYMESH_VAULT_ADDR` uses `https`
   (both refused by the configuration in `production`, warnings in `development`), the master
   key file permissions (`file` provider), that the database is reachable, that the database
   role is not a superuser and has no `BYPASSRLS` (a failure: row-level security and the audit
   triggers would not apply, see [database roles](../operations/database-roles.md)), that every
   migration is applied, the clock skew between the host and the database (a warning above 2 s,
   a failure above 30 s), that the key-encryption key works and decrypts the stored data keys
   and the audit key, and, as warnings, that the database role does not own the PayMesh tables, that a remote
   database connection verifies the server certificate (`sslmode=verify-full` or `verify-ca`; a
   failure with `PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS`), that no pepper rotation is unfinished,
   that the session cookie is `Secure` on an `https` installation, that
   `PAYMESH_METRICS_TOKEN` is set, that `PAYMESH_SECRET_PEPPER` is set and that
   `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS` is off. It exits non-zero when a check fails. It does
   not test connections to providers.
6. **Database checks at startup.** In `production`, `paymesh serve` refuses to start when the
   database role is a superuser or has `BYPASSRLS`
   (`PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE`), or when a remote database connection does not
   verify the server certificate (`PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS`). With a setting off,
   the problem is logged once instead.

## Variables

The **Source** column says where the name comes from:

- **15.3**: listed in the specification's configuration reference.
- **Notes**: required by the implementation but **not listed in spec 15.3** (added by the
  implementation notes or by the deployment artifacts). These names are part of the contract of
  this repository; spec 15.3 should be updated to include them.

### Core

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_MODE` | `all` | 15.3 | Process role: `api` (REST API, admin API, inbound webhooks, checkout), `worker` (outbox, webhook delivery, status polling, reconciliation, scheduled jobs) or `all` (both in one process; default for small installs). The same value is chosen by `paymesh serve <mode>`. |
| `PAYMESH_ENVIRONMENT_MODE` | `production` | **Notes** | `development` or `production`. `development` turns the sandbox on by default and allows an `http://` `PAYMESH_PUBLIC_BASE_URL` (for `localhost`). `production` is the safe default: sandbox off unless explicitly enabled, `PAYMESH_SECRET_PEPPER` required. Not to be confused with the per-tenant `test` / `live` environments, which exist in both modes. |
| `PAYMESH_HTTP_ADDR` | `:8080` | 15.3 | Listen address for the HTTP server (API, dashboard, checkout, `/hooks`, `/health/*`, `/metrics`). TLS is terminated by a reverse proxy (Caddy, nginx, ingress). With the systemd units, do not set it in `/etc/paymesh/paymesh.env`: each unit sets its own address (api `127.0.0.1:8080`, worker `127.0.0.1:8081`), and a value in the `EnvironmentFile=` overrides both, so the worker would try to take the api's port. |
| `PAYMESH_CONFIG_FILE` | empty | **Notes** | Path of the YAML configuration file. Empty means `./paymesh.yaml`, then `/etc/paymesh/paymesh.yaml`, whichever exists first (neither is required). A file named here must exist. The `-config` flag of the CLI commands takes precedence. Environment only. |
| `PAYMESH_PUBLIC_BASE_URL` | required | 15.3 | External URL of this installation, for example `https://pay.example.com`. Used to build provider webhook URLs (`<base>/hooks/<provider>/<connection_id>`), `checkout_url`, payment link URLs and return URLs. Changing it changes the webhook URLs you configured at providers. |
| `PAYMESH_DATA_DIR` | `/var/lib/paymesh` | **Notes** | Writable directory. It only holds the messages of the `file` e-mail transport (development). Uploaded files, reconciliation reports and exports are stored encrypted in PostgreSQL, so `api` and `worker` need no shared volume and there is nothing here to back up. The container image's root filesystem is read-only; this directory and `/tmp` are the only writable paths. |
| `PAYMESH_LOG_LEVEL` | `info` | 15.3 | `debug`, `info`, `warn`, `error`. Logs are structured JSON (`log/slog`) and always redacted. |
| `PAYMESH_TELEMETRY` | `off` | 15.3 | `on` or `off`. Reserved for opt-in anonymous product telemetry (REQ-ED-004). This release sends no telemetry, whatever the value. |
| `PAYMESH_LICENSE_FILE` | empty | 15.3 | Path to an Enterprise licence file (offline-verifiable Ed25519 signature). Empty means Community features only. An expired licence never stops payment processing (REQ-ED-003). |

### Database

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_DATABASE_URL` | required | 15.3 | PostgreSQL 15+ DSN, for example `postgres://paymesh_app:secret@db:5432/paymesh?sslmode=verify-full&sslrootcert=/etc/paymesh/db-ca.pem`. PostgreSQL is the only component required for correctness (REQ-ARC-001). Connect as a role that is not a superuser, has no `BYPASSRLS` and, ideally, does not own the tables, and run `paymesh migrate up` as the owner instead ([database roles](../operations/database-roles.md)): row-level security and the append-only audit triggers do not bind a superuser. For a database that is not on loopback or a Unix socket use `sslmode=verify-full` (or `verify-ca`) with `sslrootcert`: `require` encrypts but does not verify the server, so anyone on the network path can impersonate it. `production` refuses such a connection (`PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS`). |
| `PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE` | `true` in `production`, `false` in `development` | **Notes** | Refuse to serve when the database role is a superuser or has `BYPASSRLS`: row-level security (tenant isolation) and the append-only audit triggers would not apply to it ([database roles](../operations/database-roles.md)). `false` only logs it. |
| `PAYMESH_DATABASE_MAX_CONNS` | `20` | 15.3 | Main connection pool size **per process** (at least 4; up to 3 connections wait for notifications). Each process also keeps a fixed lookup pool of up to 4 connections (connection and tenant cache misses), so a process uses at most this value + 4. In `all` mode, background jobs use at most half of the pool. Total connections = sum over all api and worker replicas (plus the migration job); size PostgreSQL `max_connections` or PgBouncer accordingly. |
| `PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS` | `true` in `production`, `false` in `development` | **Notes** | Refuse to start when `PAYMESH_DATABASE_URL` reaches a database that is not on loopback or a Unix socket without verifying its certificate (`sslmode` below `verify-ca`): someone on the network path could impersonate the database and read the password and every query (OWASP ASVS V9.2.1, V9.2.3). Set `false` only for a private network you trust, such as the Compose network or a service mesh with mutual TLS; `paymesh doctor` then warns instead of failing. `migrate` and the other database-only commands never refuse. See [TLS to PostgreSQL](../operations/database-roles.md#tls-to-postgresql). |
| `PAYMESH_TEST_DATABASE_URL` | — | **Notes** | Tests only (`make test-integration`). Never read by `paymesh serve`. Point it at a disposable database: tests create and drop schemas. |

### Keys and secrets

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_KEK_PROVIDER` | `file` | 15.3 | Key-encryption-key provider for the credential vault: `file`, `env`, `vault_transit` (Community); `aws_kms`, `gcp_kms`, `azure_kv`, `pkcs11` (Enterprise). |
| `PAYMESH_MASTER_KEY_FILE` | — | 15.3 | For `file`: path to the 32-byte master key (random bytes). The file must be readable only by the PayMesh user (mode `0400`). Docker Compose mounts it as `/run/secrets/paymesh_master_key`, Helm as `/etc/paymesh/keys/master.key`, systemd installs use `/etc/paymesh/master.key`. Back it up **separately** from database backups. |
| `PAYMESH_MASTER_KEY` | — | **Notes** | For `env`: the master key as base64 of 32 bytes. Spec 15.3 lists the `env` provider but names no variable; this name is inferred. Discouraged on shared hosts because the environment of a process is visible to other tools. |
| `PAYMESH_VAULT_ADDR` | — | 15.3 | For `vault_transit`: HashiCorp Vault / OpenBao address, an absolute `https://` URL. The token and each data key in clear travel to it, so `production` refuses `http://` except for a loopback listener (a Vault Agent on the same host or pod, for example `http://127.0.0.1:8100`); `development` accepts it with a doctor warning. |
| `PAYMESH_VAULT_TRANSIT_KEY` | — | 15.3 | For `vault_transit`: Transit key name used to wrap DEKs. |
| `PAYMESH_VAULT_TOKEN` | — (required for `vault_transit`) | **Notes** | For `vault_transit`: Vault/OpenBao token with `encrypt` and `decrypt` on `transit/<key>` only. 15.3 does not specify Vault authentication; this release supports token auth (issue a periodic, renewable token scoped to the Transit key; AppRole/Kubernetes auth are not built in). Startup fails closed when the token cannot wrap and unwrap a probe key. |
| `PAYMESH_SECRET_PEPPER` | — (required in `production`) | **Notes** | Server-side pepper for the HMAC-SHA256 verifiers of API keys (REQ-AUTH-001). At least 32 random bytes, base64-encoded (`openssl rand -base64 32`). It is not stored in the database. Treat it like the master key and back it up separately from the database. Changing it without `PAYMESH_SECRET_PEPPER_PREVIOUS` invalidates every API key of every tenant, every dashboard password hashed with it, velocity counters, blocklist matches and payment page links; with it, they move to the new pepper as they are used ([rotating the secret pepper](../operations/pepper-rotation.md)). When it is set, dashboard password hashes are also keyed with it (Argon2id, then HMAC-SHA256 with a key derived from the pepper), so a database copy alone cannot be used to guess passwords; older hashes are converted at the user's next sign-in. `production` refuses the example values published in this repository (the Compose quick-start placeholder and the Helm CI value), because anyone could compute API key verifiers with them; generate your own before you create API keys. |
| `PAYMESH_SECRET_PEPPER_PREVIOUS` | — | **Notes** | During a rotation only: the old value of `PAYMESH_SECRET_PEPPER`, next to the new one (both base64 of at least 32 bytes, and different). API keys, dashboard passwords, velocity counters, blocklist entries, payment page links and simulator pages keyed by it keep working, and API keys, passwords and blocklist entries are re-keyed when used. `paymesh keys pepper-status` shows what still depends on it; remove it as described in [rotating the secret pepper](../operations/pepper-rotation.md). |
| `PAYMESH_CLAMAV_ADDR` | — | **Notes** | `clamd` daemon that scans uploaded files (dispute evidence, reconciliation files) before they are stored: `host:port` or `unix:/path/to/socket`. The connection has no encryption or authentication: keep it on the same host or a private network. `StreamMaxLength` in `clamd.conf` must be above the 4 MiB upload limit (its default is). While the daemon cannot be reached, uploads answer `503`. Empty: uploads are not scanned. |
| `PAYMESH_PLUGINS_FILE` | — | **Notes** | Absolute path of the [plugins file](../guides/plugins.md#the-plugins-file) that lists out-of-process adapter plugins. PayMesh launches or connects to each at start, and refuses to start when a required plugin fails its checks. In `production` a plugin PayMesh launches must be pinned (`sha256`) or signed. Empty: no plugins. |
| `PAYMESH_PLUGIN_DIR` | system temporary directory | **Notes** | Absolute path of the directory in which PayMesh makes a private (mode 0700) directory for the sockets of the plugins it launches. Unix socket paths are limited to about 100 characters: choose a short path such as `/run/paymesh`. |
| `PAYMESH_SESSION_SECURE_COOKIE` | `true` if `PAYMESH_PUBLIC_BASE_URL` starts with `https://`, else `false` | **Notes** | Sets the `Secure` flag on the dashboard session cookie (HttpOnly, SameSite=Lax). A Secure cookie is named `__Host-paymesh_session` (Path=/, no Domain, so other subdomains cannot set or shadow it); over plain-http development it is `paymesh_session`. Only the name that applies to the request is read, so upgrading from a release that used `paymesh_session` over https signs users out once. Leave the default; set `true` explicitly when TLS terminates at a proxy but the base URL is still configured as `http://` by mistake. |
| `PAYMESH_SESSION_IDLE_TIMEOUT` | `30m` | **Notes** | A dashboard session not used for this long ends (Go duration, minimum `5m`, at most `PAYMESH_SESSION_MAX_AGE`). Activity is recorded at most once a minute. Any authenticated dashboard request counts as use, including the dashboard's own background refreshes. |
| `PAYMESH_SESSION_MAX_AGE` | `12h` | **Notes** | A dashboard session ends this long after sign-in, however active (Go duration, `15m` to `720h`). Lowering it also shortens sessions issued before the change. The defaults follow OWASP ASVS 4.0 V3.3.2 (re-authentication after 30 minutes idle or 12 hours). |
| `PAYMESH_PASSWORD_BREACH_CHECK` | `off` | **Notes** | `off` or `hibp`. With `hibp`, a new dashboard password (password change, accepted invitation) is also looked up in the Have I Been Pwned "Pwned Passwords" range API and refused when it appears in a known breach. Only the first 5 hex digits of the password's SHA-1 leave the server, with the `Add-Padding` header; the server needs outbound HTTPS to `api.pwnedpasswords.com`. The lookup times out after 3 seconds and fails open: the password is accepted and a `WARN` line is logged. A built-in list of common passwords is always applied. |

### E-mail and security keys

PayMesh e-mails invitations, password reset links, security notices to dashboard users, notices
of automatically disabled webhook endpoints to the owners, [alerts](../guides/alerts.md), and live
payment links with `customer_notify.email`. Messages are queued in PostgreSQL, encrypted, and sent by the worker.

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_EMAIL_TRANSPORT` | `file` in `development`, `off` in `production` | **Notes** | `smtp`, `file` (development only: one `.eml` file per message) or `off`. With `off`, "Forgot your password?" answers that an administrator must help (`paymesh users password-reset-link`). |
| `PAYMESH_EMAIL_FROM` | `PayMesh <no-reply@localhost>` for `file`; required for `smtp` | **Notes** | Sender, as an address or `Name <address>`. |
| `PAYMESH_EMAIL_FILE_DIR` | `$PAYMESH_DATA_DIR/mail` | **Notes** | Directory of the `file` transport. |
| `PAYMESH_SMTP_ADDR` | — (required for `smtp`) | **Notes** | Mail relay, `host:port`. |
| `PAYMESH_SMTP_USERNAME`, `PAYMESH_SMTP_PASSWORD` | — | **Notes** | Relay credentials, both or neither. Sent over TLS only. |
| `PAYMESH_SMTP_TLS` | `starttls` | **Notes** | `starttls` (required, never skipped), `implicit` (port 465) or `none` (a relay on the same host only). The relay's certificate is verified. |
| `PAYMESH_WEBAUTHN_RP_ID` | host of `PAYMESH_PUBLIC_BASE_URL` | **Notes** | Domain security keys and passkeys are bound to: that host or a parent domain of it. Empty, with security keys and passkey sign-in off, when the host is an IP address. Changing it makes every registered key unusable. |

### Redis and RabbitMQ (not used in this release)

This release does not use Redis or RabbitMQ, even when these addresses are set. PostgreSQL carries
the queues and the state shared between replicas. The names are accepted so that configurations
written for spec 15.3 still start; when one is set, `paymesh serve` logs that it is not used.

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_REDIS_URL` | empty | 15.3 | Not used. Spec 15.3 describes it as an optional Redis 7+ / Valkey for rate-limit and health counters. |
| `PAYMESH_RABBITMQ_URL` | empty | 15.3 | Not used. Spec 15.3 describes it as an optional RabbitMQ 3.13+ for fan-out of events. Events reach your systems through webhooks and `GET /v1/events`. |

### Worker and webhooks

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_WORKER_CONCURRENCY` | `32` | 15.3 | Concurrent jobs per worker process (outbox dispatch, webhook deliveries, status inquiries, reconciliation). |
| `PAYMESH_WEBHOOK_MAX_ATTEMPTS` | `9` | 15.3 | Delivery attempts per event per endpoint before the delivery is `dead` (DLQ). Default schedule: immediately, 1 m, 5 m, 30 m, 2 h, 5 h, 10 h, 10 h, 10 h, each with +/-20% jitter. |
| `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS` | `false` | 15.3 | Self-hosted only. Allows merchant webhook endpoints on private address ranges (SSRF protection is otherwise strict, REQ-WHO-003). Loopback, link-local and cloud-metadata ranges should still be avoided. |

### Retention

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_IDEMPOTENCY_RETENTION` | `720h` | 15.3 | How long idempotency records are kept. Minimum `168h` (7 days); startup fails below that. |
| `PAYMESH_INBOUND_PAYLOAD_RETENTION` | `720h` | 15.3 | How long encrypted inbound provider webhook bodies are kept. |

The other periods of spec 15 §15.8 are fixed in this release (events 30 days, request logs 7 days,
reconciliation data 2 years, analytics 25 months); the hashed counters of velocity risk rules are
kept 48 hours. Payments and the audit log are never deleted.
Customer personal data follows the account setting `customer_retention_days`.

### Sandbox

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_SANDBOX_ENABLED` | `true` when `PAYMESH_ENVIRONMENT_MODE=development`, else `false` | 15.3 | Enables the sandbox adapter and `/sandbox/...` simulator pages. The sandbox can never be used on a live connection (REQ-SBX-002), so enabling it in production only affects `test` environments. |

### Rate limits

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_RATE_LIMIT_STORE` | `memory` | **Notes** | Where the rate-limit buckets live: the API limits of 04 §4.1.5 (per tenant and environment, reads and writes separately; per checkout session for checkout.js) and the sign-in brute-force limits. `memory`: in each API process, so with N API replicas the effective limits are N times the configured ones; right for a single API process (Compose, systemd). `postgres`: in the unlogged table `rate_limit_buckets`, shared by every API replica: one single-row statement per limited request on the existing connection pool, timed by the database clock. When the database fails or does not answer within 50 ms, the request is decided by that process's own buckets instead (never a `5xx`), the shared store is skipped for 1 s, a warning is logged at most once a minute and `paymesh_rate_limit_fallback_total` counts it. The worker's `ratelimit.purge` job deletes idle rows every minute. The Helm chart sets `postgres`. |
| `PAYMESH_RATE_LIMIT_WRITE_RPS` | `100` | **Notes** | Sustained requests per second for mutating API calls (`POST`, `PUT`, `PATCH`, `DELETE`), per tenant and environment (04 §4.1.5). Whole number from 1 to 100000. |
| `PAYMESH_RATE_LIMIT_WRITE_BURST` | `200` | **Notes** | Burst for mutating API calls: how many may arrive at once before the sustained rate applies. Whole number from 1 to 1000000. `RateLimit-Limit` reports it. |
| `PAYMESH_RATE_LIMIT_READ_RPS` | `200` | **Notes** | Sustained requests per second for reads (`GET`), per tenant and environment. Whole number from 1 to 100000. |
| `PAYMESH_RATE_LIMIT_READ_BURST` | `400` | **Notes** | Burst for reads. Whole number from 1 to 1000000. |

The limits apply per process with `memory` and to the whole installation with `postgres`. Checkout.js calls are limited per checkout session with the same values. The sign-in limits (10 attempts, then one every 6 s, per client IP address, per e-mail address and per signed-in user re-entering a password) are fixed.

### Network and observability

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_TRUSTED_PROXIES` | empty | 15.3 | Comma-separated CIDRs whose `X-Forwarded-For` / `X-Forwarded-Proto` headers are trusted (your load balancer or reverse proxy). Empty means the socket peer address is used. Client IPs feed rate limits, risk rules, API key IP allowlists and audit records, so set this precisely. |
| `PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT` | empty | 15.3 | OTLP endpoint (for example `http://jaeger:4318`). Empty disables tracing. Spans (15 §15.1.3) are exported over OTLP/HTTP with JSON encoding: `POST <endpoint>/v1/traces`, `Content-Type: application/json` (the path is not appended twice when the URL already ends in `/v1/traces`). gRPC and protobuf encoding are not supported; point it at the collector's HTTP receiver (port 4318). Batches go out every 5 s or at 512 spans; at most 2048 spans wait in memory and the rest are dropped (never blocking requests); failed exports are not retried. Only allow-listed attributes are exported (ids, codes, HTTP method, status and route pattern, provider, outcome classes): never bodies, query strings, VPAs, e-mail addresses, card data or secrets. Incoming W3C `traceparent` headers are continued, and outbox rows store the trace context so webhook delivery spans join the originating trace. Metrics are always exposed in Prometheus format at `/metrics`. |
| `PAYMESH_OTEL_TRACES_SAMPLER_ARG` | `1` | Notes | Sampling ratio for root spans, from `0` to `1` (for example `0.1` keeps 10% of traces). Spans that have a parent (an incoming `traceparent`, or the trace context stored on an outbox event) follow the parent's sampled flag. Read from the environment only (no YAML key) and only used when the OTLP endpoint is set; an invalid value stops `paymesh serve`. |
| `PAYMESH_METRICS_TOKEN` | empty | **Notes** | Bearer token `/metrics` requires (api and worker processes): scrapers send `Authorization: Bearer <token>`, compared in constant time; without it the answer is `401`. At least 16 characters (`openssl rand -hex 32`). Empty leaves `/metrics` open to anyone who can reach the listener: the proxy configurations in `deploy/` (Caddy, nginx, the Helm ingress) block `/metrics` and `/health/details` publicly either way, so set a token whenever anything other than your Prometheus can reach port 8080. The Helm chart wires it with `metrics.requireToken` (Secret key `metrics-token`, also used by the ServiceMonitor). |
| `PAYMESH_HEARTBEAT_URL` | empty | Notes | [Outside monitoring](../guides/alerts.md#outside-monitoring): a worker sends `POST <url>` with a small JSON status every `PAYMESH_HEARTBEAT_INTERVAL`, but only while the database answers and neither the oldest waiting outbox event nor the most overdue job is older than `PAYMESH_HEARTBEAT_MAX_LAG`. Point it at a check of Healthchecks.io, Better Stack, Cronitor or your own monitor, which alerts when the pings stop. The URL usually holds the monitor's token: it is never logged, must be https outside development (http is accepted for a monitor on this host), and must not carry a user name or password. Empty turns the heartbeat off. |
| `PAYMESH_HEARTBEAT_FAIL_URL` | empty | Notes | Pinged instead of `PAYMESH_HEARTBEAT_URL` while a check fails, with the problems in the body (for example `https://hc-ping.com/<uuid>/fail`), so the monitor alerts at once instead of after its grace period. Requires `PAYMESH_HEARTBEAT_URL`. |
| `PAYMESH_HEARTBEAT_INTERVAL` | `1m` | Notes | Time between pings, `30s` to `1h`. Set the monitor's period to the same value and its grace time to at least one more interval. |
| `PAYMESH_HEARTBEAT_MAX_LAG` | `5m` | Notes | How long events or due jobs may wait before the workers count as stuck, `1m` to `1h`. |

## Names not in spec 15.3

| Variable | Why it exists |
|---|---|
| `PAYMESH_ENVIRONMENT_MODE` | 15.3 says sandbox defaults to "true in development" without naming the setting that defines development. |
| `PAYMESH_DATA_DIR` | Place for files PayMesh writes outside the database; 15.3 does not define one. |
| `PAYMESH_SECRET_PEPPER` | REQ-AUTH-001 requires an HMAC verifier "with server pepper"; 15.3 has no variable for it. |
| `PAYMESH_SECRET_PEPPER_PREVIOUS` | OWASP ASVS V1.6.1 and V1.6.3: the pepper can be replaced without invalidating API keys and passwords; 15.3 has no variable for it. |
| `PAYMESH_SESSION_SECURE_COOKIE` | Implementation notes §2.1: Secure cookie "when served over HTTPS". |
| `PAYMESH_SESSION_IDLE_TIMEOUT`, `PAYMESH_SESSION_MAX_AGE` | 09 §9.5 requires dashboard sessions but 15.3 names no lifetime settings; the defaults follow OWASP ASVS V3.3.2. |
| `PAYMESH_PASSWORD_BREACH_CHECK` | OWASP ASVS V2.1.7 (passwords checked against breached-password sets); 15.3 has no variable for it. Off by default because it needs outbound network access. |
| `PAYMESH_EMAIL_TRANSPORT`, `PAYMESH_EMAIL_FROM`, `PAYMESH_EMAIL_FILE_DIR`, `PAYMESH_SMTP_ADDR`, `PAYMESH_SMTP_USERNAME`, `PAYMESH_SMTP_PASSWORD`, `PAYMESH_SMTP_TLS` | 07 §7.2.3 and OWASP ASVS V2.2.3 and V2.5.6 need e-mail; 15.3 has no mail settings. |
| `PAYMESH_WEBAUTHN_RP_ID` | OWASP ASVS V2.2.4 (phishing-resistant second factor); 15.3 has no variable for it. |
| `PAYMESH_MASTER_KEY` | 15.3 lists the `env` KEK provider but no variable name. |
| `PAYMESH_VAULT_TOKEN` | 15.3 lists `vault_transit` but no authentication setting. |
| `PAYMESH_API_KEY` (or `PAYMESH_SECRET_KEY`), `PAYMESH_API_BASE` | CLI only: the commands that call the API (`listen`, `trigger`, `connection`, `routing`, `payments`). |
| `PAYMESH_INIT_ADMIN_PASSWORD` | CLI only: owner password for `paymesh init` in automated installs (otherwise generated and printed once). |
| `PAYMESH_OTEL_TRACES_SAMPLER_ARG` | 15.1.3 asks for traces but 15.3 has no sampling setting; the name follows the OpenTelemetry `OTEL_TRACES_SAMPLER_ARG` convention (the sampler itself is always parent-based ratio). |
| `PAYMESH_RATE_LIMIT_STORE` | 04 §4.1.5 limits are per tenant, which several API replicas can only enforce together through shared state; 15.3 names only Redis (`PAYMESH_REDIS_URL`, not used in this release) for rate-limit counters. |
| `PAYMESH_RATE_LIMIT_WRITE_RPS`, `PAYMESH_RATE_LIMIT_WRITE_BURST`, `PAYMESH_RATE_LIMIT_READ_RPS`, `PAYMESH_RATE_LIMIT_READ_BURST` | 04 §4.1.5: "Self-hosted operators configure limits"; 15.3 names no variables for them. |
| `PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS` | OWASP ASVS V9.2.1 and V9.2.3 require verified TLS to the database; 15.3 leaves it to the `sslmode` in the URL. |
| `PAYMESH_DATABASE_REQUIRE_RESTRICTED_ROLE` | 16 §16.2 relies on row-level security, which privileged roles bypass; 15.3 has no setting for it. |
| `PAYMESH_CLAMAV_ADDR` | OWASP ASVS V12.4.2 (uploads scanned for malware); 15.3 has no variable for it. |
| `PAYMESH_PLUGINS_FILE`, `PAYMESH_PLUGIN_DIR` | 05 §5.6 describes out-of-process plugins but 15.3 has no setting for them. |
| `PAYMESH_TEST_DATABASE_URL` | Integration tests (implementation notes §5). |
| `PAYMESH_CONFIG_FILE` | 15.3 allows a `paymesh.yaml` but does not say where it is read from. |
| `PAYMESH_METRICS_TOKEN` | 15.1.2 exposes `/metrics` for operators but 15.3 has no way to authenticate the scrape. |
| `PAYMESH_HEARTBEAT_URL`, `PAYMESH_HEARTBEAT_FAIL_URL`, `PAYMESH_HEARTBEAT_INTERVAL`, `PAYMESH_HEARTBEAT_MAX_LAG` | 14 §14.3 alerts come from the worker and the database, so they cannot report their own outage; 15.3 has no outside-monitoring setting. |

## Sample `paymesh.yaml`

Keys are the variable names without the `PAYMESH_` prefix, in lower case. Secrets are left to the
environment.

```yaml
# /etc/paymesh/paymesh.yaml
mode: all
environment_mode: production
http_addr: ":8080"
public_base_url: "https://pay.example.com"
data_dir: /var/lib/paymesh
log_level: info

database_max_conns: 20
# database_url: set PAYMESH_DATABASE_URL in the environment

kek_provider: file
master_key_file: /etc/paymesh/master.key

worker_concurrency: 32
webhook_max_attempts: 9
webhook_allow_private_networks: false

idempotency_retention: 720h
inbound_payload_retention: 720h

sandbox_enabled: false
rate_limit_store: memory   # postgres when several API processes run
rate_limit_write_rps: 100
rate_limit_write_burst: 200
rate_limit_read_rps: 200
rate_limit_read_burst: 400
trusted_proxies: "127.0.0.1/32,10.0.0.0/8"
otel_exporter_otlp_endpoint: ""
telemetry: off
license_file: ""
```

## Sample `/etc/paymesh/paymesh.env`

Used by the systemd units (`EnvironmentFile=/etc/paymesh/paymesh.env`). Owner `root:paymesh`,
mode `0640`.

```sh
# Required
PAYMESH_PUBLIC_BASE_URL=https://pay.example.com
# The restricted application role (docs/operations/database-roles.md). For a database on
# another host: sslmode=verify-full&sslrootcert=/etc/paymesh/db-ca.pem (production refuses a
# remote connection that does not verify the server, PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS)
PAYMESH_DATABASE_URL=postgres://paymesh_app:CHANGE_ME@127.0.0.1:5432/paymesh?sslmode=require
PAYMESH_SECRET_PEPPER=CHANGE_ME_openssl_rand_base64_32

# Keys
PAYMESH_KEK_PROVIDER=file
PAYMESH_MASTER_KEY_FILE=/etc/paymesh/master.key

# Runtime
PAYMESH_ENVIRONMENT_MODE=production
PAYMESH_DATA_DIR=/var/lib/paymesh
PAYMESH_LOG_LEVEL=info
PAYMESH_DATABASE_MAX_CONNS=20
PAYMESH_WORKER_CONCURRENCY=32
PAYMESH_TRUSTED_PROXIES=127.0.0.1/32

# Do not set PAYMESH_HTTP_ADDR here. The api unit listens on 127.0.0.1:8080 and the
# worker unit on 127.0.0.1:8081. A value in this file would give both the same port.

# Optional
#PAYMESH_METRICS_TOKEN=CHANGE_ME_openssl_rand_hex_32
#PAYMESH_HEARTBEAT_URL=https://hc-ping.com/CHANGE_ME
#PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
#PAYMESH_OTEL_TRACES_SAMPLER_ARG=0.1
#PAYMESH_LICENSE_FILE=/etc/paymesh/license.json
```

The `paymesh-migrate` unit also reads `/etc/paymesh/paymesh-migrate.env` when it exists. Put the
schema owner's DSN there, so migrations run as the owner and the api and worker units as the
restricted role. Make it `root:root` mode `0600`: systemd reads `EnvironmentFile=` before it
switches to the `paymesh` user, so the api and worker processes cannot read the owner password
([database roles](../operations/database-roles.md)):

```sh
# /etc/paymesh/paymesh-migrate.env
PAYMESH_DATABASE_URL=postgres://paymesh:CHANGE_ME_OWNER@127.0.0.1:5432/paymesh?sslmode=require
```

`PAYMESH_MODE` and `PAYMESH_HTTP_ADDR` are not set in the file: each unit sets them with
`Environment=` and runs `paymesh serve api` or `paymesh serve worker` explicitly. systemd gives
`EnvironmentFile=` values precedence over `Environment=`, so a value in this file would apply to
every unit.

## Generating secrets

```sh
# Master key (32 random bytes), readable only by the paymesh user
sudo install -d -m 0750 -o root -g paymesh /etc/paymesh
sudo sh -c 'openssl rand -out /etc/paymesh/master.key 32'
sudo chown paymesh:paymesh /etc/paymesh/master.key && sudo chmod 0400 /etc/paymesh/master.key

# Pepper
openssl rand -base64 32
```

Back up the master key and the pepper outside the database backup set
(see [backup and restore](../operations/backup-restore.md)). Losing the master key makes every
stored provider credential and webhook secret unrecoverable; losing the pepper invalidates every
API key.
