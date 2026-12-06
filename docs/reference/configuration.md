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
   `PAYMESH_SECRET_PEPPER`) should come from a secret store (Docker secret, Kubernetes Secret,
   systemd `EnvironmentFile` with mode 0600). They are never logged.
5. `paymesh doctor` checks the effective configuration, database reachability, migration version,
   key file permissions, clock skew, egress to configured providers and TLS.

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
| `PAYMESH_HTTP_ADDR` | `:8080` | 15.3 | Listen address for the HTTP server (API, dashboard, checkout, `/hooks`, `/health/*`, `/metrics`). TLS is terminated by a reverse proxy (Caddy, nginx, ingress). |
| `PAYMESH_PUBLIC_BASE_URL` | required | 15.3 | External URL of this installation, for example `https://pay.example.com`. Used to build provider webhook URLs (`<base>/hooks/<provider>/<connection_id>`), `checkout_url`, payment link URLs and return URLs. Changing it changes the webhook URLs you configured at providers. |
| `PAYMESH_DATA_DIR` | `/var/lib/paymesh` | **Notes** | Writable directory for uploaded files (`POST /v1/admin/files`, reconciliation reports), generated export files (`/v1/admin/exports`) and files written by `paymesh init`. Must be persistent if `api` and `worker` share uploaded files; on Kubernetes use a ReadWriteMany volume for multi-replica installs. The container image's root filesystem is read-only; this directory and `/tmp` are the only writable paths. |
| `PAYMESH_LOG_LEVEL` | `info` | 15.3 | `debug`, `info`, `warn`, `error`. Logs are structured JSON (`log/slog`) and always redacted. |
| `PAYMESH_TELEMETRY` | `off` | 15.3 | Opt-in anonymous product telemetry. Community Edition never sends telemetry unless this is set (REQ-ED-004). |
| `PAYMESH_LICENSE_FILE` | empty | 15.3 | Path to an Enterprise licence file (offline-verifiable Ed25519 signature). Empty means Community features only. An expired licence never stops payment processing (REQ-ED-003). |

### Database

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_DATABASE_URL` | required | 15.3 | PostgreSQL 15+ DSN, for example `postgres://paymesh:secret@db:5432/paymesh?sslmode=verify-full`. PostgreSQL is the only component required for correctness (REQ-ARC-001). |
| `PAYMESH_DATABASE_MAX_CONNS` | `20` | 15.3 | Main connection pool size **per process**. Each process also keeps a fixed lookup pool of up to 4 connections (connection and tenant cache misses), so a process uses at most this value + 4. Total connections = sum over all api and worker replicas (plus the migration job); size PostgreSQL `max_connections` or PgBouncer accordingly. |
| `PAYMESH_TEST_DATABASE_URL` | — | **Notes** | Tests only (`make test-integration`). Never read by `paymesh serve`. Point it at a disposable database: tests create and drop schemas. |

### Keys and secrets

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_KEK_PROVIDER` | `file` | 15.3 | Key-encryption-key provider for the credential vault: `file`, `env`, `vault_transit` (Community); `aws_kms`, `gcp_kms`, `azure_kv`, `pkcs11` (Enterprise). |
| `PAYMESH_MASTER_KEY_FILE` | — | 15.3 | For `file`: path to the 32-byte master key (random bytes). The file must be readable only by the PayMesh user (mode `0400`). Docker Compose mounts it as `/run/secrets/paymesh_master_key`, Helm as `/etc/paymesh/keys/master.key`, systemd installs use `/etc/paymesh/master.key`. Back it up **separately** from database backups. |
| `PAYMESH_MASTER_KEY` | — | **Notes** | For `env`: the master key as base64 of 32 bytes. Spec 15.3 lists the `env` provider but names no variable; this name is inferred. Discouraged on shared hosts because the environment of a process is visible to other tools. |
| `PAYMESH_VAULT_ADDR` | — | 15.3 | For `vault_transit`: HashiCorp Vault / OpenBao address. |
| `PAYMESH_VAULT_TRANSIT_KEY` | — | 15.3 | For `vault_transit`: Transit key name used to wrap DEKs. |
| `PAYMESH_VAULT_TOKEN` | — (required for `vault_transit`) | **Notes** | For `vault_transit`: Vault/OpenBao token with `encrypt` and `decrypt` on `transit/<key>` only. 15.3 does not specify Vault authentication; this release supports token auth (issue a periodic, renewable token scoped to the Transit key; AppRole/Kubernetes auth are not built in). Startup fails closed when the token cannot wrap and unwrap a probe key. |
| `PAYMESH_SECRET_PEPPER` | — (required in `production`) | **Notes** | Server-side pepper for the HMAC-SHA256 verifiers of API keys (REQ-AUTH-001). At least 32 random bytes, base64-encoded (`openssl rand -base64 32`). It is not stored in the database. **Changing it invalidates every API key** of every tenant; treat it like the master key (backed up, never rotated casually). |
| `PAYMESH_SESSION_SECURE_COOKIE` | `true` if `PAYMESH_PUBLIC_BASE_URL` starts with `https://`, else `false` | **Notes** | Sets the `Secure` flag on the dashboard `paymesh_session` cookie (HttpOnly, SameSite=Lax). Leave the default; set `true` explicitly when TLS terminates at a proxy but the base URL is still configured as `http://` by mistake. |

### Optional accelerators

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_REDIS_URL` | empty (disabled) | 15.3 | Redis 7+ / Valkey for rate-limit and health counters. Never a source of truth; PayMesh is correct without it. |
| `PAYMESH_RABBITMQ_URL` | empty (disabled) | 15.3 | RabbitMQ 3.13+ for fan-out of events to merchant systems. The PostgreSQL outbox remains the source of truth. |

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

Other retention defaults (payments 10 years, audit 7 years, events 30 days, request logs 7 days,
see spec 15 §15.8) are tenant/operator settings, not environment variables.

### Sandbox

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_SANDBOX_ENABLED` | `true` when `PAYMESH_ENVIRONMENT_MODE=development`, else `false` | 15.3 | Enables the sandbox adapter and `/sandbox/...` simulator pages. The sandbox can never be used on a live connection (REQ-SBX-002), so enabling it in production only affects `test` environments. |

### Network and observability

| Variable | Default | Source | Description |
|---|---|---|---|
| `PAYMESH_TRUSTED_PROXIES` | empty | 15.3 | Comma-separated CIDRs whose `X-Forwarded-For` / `X-Forwarded-Proto` headers are trusted (your load balancer or reverse proxy). Empty means the socket peer address is used. Client IPs feed rate limits, risk rules, API key IP allowlists and audit records, so set this precisely. |
| `PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT` | empty | 15.3 | OTLP endpoint (for example `http://jaeger:4318`). Empty disables tracing. Spans (15 §15.1.3) are exported over OTLP/HTTP with JSON encoding: `POST <endpoint>/v1/traces`, `Content-Type: application/json` (the path is not appended twice when the URL already ends in `/v1/traces`). gRPC and protobuf encoding are not supported; point it at the collector's HTTP receiver (port 4318). Batches go out every 5 s or at 512 spans; at most 2048 spans wait in memory and the rest are dropped (never blocking requests); failed exports are not retried. Only allow-listed attributes are exported (ids, codes, HTTP method, status and route pattern, provider, outcome classes): never bodies, query strings, VPAs, e-mail addresses, card data or secrets. Incoming W3C `traceparent` headers are continued, and outbox rows store the trace context so webhook delivery spans join the originating trace. Metrics are always exposed in Prometheus format at `/metrics`. |
| `PAYMESH_OTEL_TRACES_SAMPLER_ARG` | `1` | Notes | Sampling ratio for root spans, from `0` to `1` (for example `0.1` keeps 10% of traces). Spans that have a parent (an incoming `traceparent`, or the trace context stored on an outbox event) follow the parent's sampled flag. Read from the environment only (no YAML key) and only used when the OTLP endpoint is set; an invalid value stops `paymesh serve`. |

## Names not in spec 15.3

| Variable | Why it exists |
|---|---|
| `PAYMESH_ENVIRONMENT_MODE` | 15.3 says sandbox defaults to "true in development" without naming the setting that defines development. |
| `PAYMESH_DATA_DIR` | Uploaded reconciliation files and exports need a storage location; 15.3 does not define one. |
| `PAYMESH_SECRET_PEPPER` | REQ-AUTH-001 requires an HMAC verifier "with server pepper"; 15.3 has no variable for it. |
| `PAYMESH_SESSION_SECURE_COOKIE` | Implementation notes §2.1: Secure cookie "when served over HTTPS". |
| `PAYMESH_MASTER_KEY` | 15.3 lists the `env` KEK provider but no variable name. |
| `PAYMESH_VAULT_TOKEN` | 15.3 lists `vault_transit` but no authentication setting. |
| `PAYMESH_API_KEY`, `PAYMESH_API_BASE` | CLI only: the commands that call the API (`listen`, `trigger`, `connection`, `routing`, `payments`). |
| `PAYMESH_INIT_ADMIN_PASSWORD` | CLI only: owner password for `paymesh init` in automated installs (otherwise generated and printed once). |
| `PAYMESH_OTEL_TRACES_SAMPLER_ARG` | 15.1.3 asks for traces but 15.3 has no sampling setting; the name follows the OpenTelemetry `OTEL_TRACES_SAMPLER_ARG` convention (the sampler itself is always parent-based ratio). |
| `PAYMESH_TEST_DATABASE_URL` | Integration tests (implementation notes §5). |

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
trusted_proxies: "127.0.0.1/32,10.0.0.0/8"
otel_exporter_otlp_endpoint: ""
redis_url: ""
rabbitmq_url: ""
telemetry: off
license_file: ""
```

## Sample `/etc/paymesh/paymesh.env`

Used by the systemd units (`EnvironmentFile=/etc/paymesh/paymesh.env`). Owner `root:paymesh`,
mode `0640`.

```sh
# Required
PAYMESH_PUBLIC_BASE_URL=https://pay.example.com
PAYMESH_DATABASE_URL=postgres://paymesh:CHANGE_ME@127.0.0.1:5432/paymesh?sslmode=require
PAYMESH_SECRET_PEPPER=CHANGE_ME_openssl_rand_base64_32

# Keys
PAYMESH_KEK_PROVIDER=file
PAYMESH_MASTER_KEY_FILE=/etc/paymesh/master.key

# Runtime
PAYMESH_ENVIRONMENT_MODE=production
PAYMESH_HTTP_ADDR=127.0.0.1:8080
PAYMESH_DATA_DIR=/var/lib/paymesh
PAYMESH_LOG_LEVEL=info
PAYMESH_DATABASE_MAX_CONNS=20
PAYMESH_WORKER_CONCURRENCY=32
PAYMESH_TRUSTED_PROXIES=127.0.0.1/32

# Optional
#PAYMESH_REDIS_URL=redis://127.0.0.1:6379/0
#PAYMESH_RABBITMQ_URL=amqp://paymesh:CHANGE_ME@127.0.0.1:5672/
#PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
#PAYMESH_OTEL_TRACES_SAMPLER_ARG=0.1
#PAYMESH_LICENSE_FILE=/etc/paymesh/license.json
```

`PAYMESH_MODE` is not set in the file: each unit runs `paymesh serve api` or `paymesh serve
worker` explicitly.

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
