# Self-hosting PayMesh

PayMesh is one binary, `paymesh`, with PostgreSQL as its only required dependency. This release
does not use Redis or RabbitMQ, even when `PAYMESH_REDIS_URL` or `PAYMESH_RABBITMQ_URL` is set:
PostgreSQL carries the queues and the state shared between replicas.

## Process modes

| Mode | Command | Responsibility |
|---|---|---|
| api | `paymesh serve api` | Merchant and admin API, inbound provider webhooks (`/hooks/...`), checkout, dashboard |
| worker | `paymesh serve worker` | Outbox dispatch, webhook delivery, status polling, reconciliation, scheduled jobs |
| all | `paymesh serve all` | api + worker in one process (default, `PAYMESH_MODE=all`) |
| migrate | `paymesh migrate up` | Database migrations (advisory lock; concurrent runs wait) |

All durable work is scheduled in PostgreSQL and claimed with `FOR UPDATE SKIP LOCKED`, so any
number of worker replicas is safe.

## Topologies

### Single node (Community default)

```text
Caddy/Nginx (TLS) ─► paymesh serve all ─► PostgreSQL 15+
```

Start with 2 vCPU, 4 GB RAM and 40 GB SSD. [Performance](../operations/performance.md) has the
measured results, sizing advice and why the database should be in the same availability zone.

### High availability

```text
Load balancer
   ├─ api replicas (N ≥ 2, stateless)
   └─ worker replicas (N ≥ 2)
PostgreSQL primary + synchronous standby (Patroni or a managed service)
```

Use the same image and configuration for every replica; only `PAYMESH_MODE` differs.

## Deployment options

| Option | Location | Notes |
|---|---|---|
| Docker Compose | [`deploy/compose/`](../../deploy/compose/README.md) | `paymesh` (all mode), `postgres`, init `migrate` service; profiles `observability` and `caddy` (the `redis` and `rabbitmq` profiles start containers this release does not use) |
| Kubernetes (Helm) | [`deploy/helm/paymesh/`](../../deploy/helm/paymesh) | Separate api/worker Deployments, HPA, PDBs, NetworkPolicies, migration Job as pre-install/pre-upgrade hook, optional ServiceMonitor |
| systemd | [`deploy/systemd/`](../../deploy/systemd) | `paymesh-api.service`, `paymesh-worker.service`, `paymesh-migrate.service` (one-shot), hardened units, `EnvironmentFile=/etc/paymesh/paymesh.env` |
| Container image | `ghcr.io/paymesh/paymesh:<version>` | Distroless static, non-root UID 65532, read-only root filesystem friendly |
| Binaries | Release page | linux/amd64, linux/arm64, darwin/arm64 (development); signed, with checksums and SBOM |

### Helm

```bash
helm install paymesh deploy/helm/paymesh -f my-values.yaml
```

The chart expects a Secret with keys `database-url`, `master-key` and `secret-pepper` (or creates
one from values; `existingSecret` is supported). The master key is mounted read-only at
`/etc/paymesh/keys/master.key`. Probes use `/health/live` and `/health/ready`; termination grace
is 30 s so in-flight requests finish during rolling updates.

### systemd

Install the binary at `/usr/local/bin/paymesh`, create a `paymesh` system user, data directory
`/var/lib/paymesh`, configuration `/etc/paymesh/paymesh.env`, and the master key
`/etc/paymesh/master.key` (owner `paymesh`, mode `0400`). Run the migrations with
`sudo systemctl start paymesh-migrate` (it runs `paymesh migrate up`) before starting
`paymesh-api` and `paymesh-worker`. The api unit listens on `127.0.0.1:8080` and the worker on
`127.0.0.1:8081`; do not set `PAYMESH_HTTP_ADDR` in `paymesh.env`, because a value there
overrides both units' own setting
([sample file](../reference/configuration.md#sample-etcpaymeshpaymeshenv)).

## Reverse proxy and TLS

PayMesh speaks plain HTTP on `PAYMESH_HTTP_ADDR` (default `:8080`); terminate TLS 1.2+ in front of
it. Ready-made configurations: [`deploy/caddy/Caddyfile`](../../deploy/caddy/Caddyfile) (automatic
certificates) and [`deploy/nginx/paymesh.conf`](../../deploy/nginx/paymesh.conf).

Requirements for any proxy:

- HSTS on the dashboard and hosted checkout.
- Body size limits: 256 KiB for the API, 1 MiB for `/hooks/`, 4200 KiB for `/v1/admin/files` (PayMesh enforces the same limits and
  returns `413`).
- A response timeout of at least 100 seconds for `POST /v1/disputes/{id}/evidence`: every evidence file is sent to the provider while
  the request waits.
- No caching of `/checkout/*` (except `/checkout/assets/*` and `/checkout/v1/checkout.js`) and
  `/pay/*` and `/page/*`. A CDN rule such as "cache everything" that ignores `Cache-Control: no-store` could show
  one customer another customer's payment page.
- Access logs must not store the query string or the `Location` and `Set-Cookie` response headers
  of `/checkout/*`, `/pay/*` and `/page/*`: they carry checkout secrets.
- No response buffering for `/v1/events/stream` (Server-Sent Events used by `paymesh listen`).
- Pass `X-Forwarded-For` / `X-Forwarded-Proto`, and list the proxy's addresses in
  `PAYMESH_TRUSTED_PROXIES` (only those CIDRs may set `X-Forwarded-For`).
- `PAYMESH_PUBLIC_BASE_URL` must be the external HTTPS URL; it is used to build provider webhook
  URLs (`/hooks/{provider_code}/{connection_id}`), checkout URLs and return URLs.
- `/metrics` and `/health/details` should not be exposed publicly. Set `PAYMESH_METRICS_TOKEN`
  so `/metrics` also needs a bearer token.

## Use your own PostgreSQL

PayMesh needs a PostgreSQL 15+ database, and it stores everything there: payments, customers,
connections with their encrypted credentials, uploaded files, the audit log and the job queues.
Only the master key (or Vault) and the secret pepper live outside it. You choose where that
database runs:

| | Bundled database | Your own database |
|---|---|---|
| What | The `postgres` service of [Docker Compose](../../deploy/compose/README.md) | A managed service (Amazon RDS, Cloud SQL, Azure Database) or a server you already run |
| Data lives | In the Compose volume on the PayMesh host | On that database server |
| Set up | Automatic: Compose creates the roles and runs the migrations | Once, by hand: the steps below |
| Backups, upgrades, high availability | Yours, on the PayMesh host | Your provider's or your DBA's tooling, plus `paymesh backup` |

For your own database:

1. As an administrator, create the schema owner and the database:
   `CREATE ROLE paymesh LOGIN PASSWORD '...'` and `CREATE DATABASE paymesh OWNER paymesh`.
2. Create the application role `paymesh_app` ([SQL](../operations/database-roles.md#sql)). On a
   new database, run its `CREATE ROLE`, `GRANT` and `ALTER DEFAULT PRIVILEGES` statements now and
   the three `REVOKE` statements after step 3.
3. Run `paymesh migrate up` with `PAYMESH_DATABASE_URL` set to the **owner**. It creates every
   table; later upgrades run it again.
4. Set `PAYMESH_DATABASE_URL` to the **application role** for `paymesh serve` and every other
   command, with `sslmode=verify-full` when the database is on another host.
5. Run `paymesh init` once (first tenant, admin user, test key), then `paymesh doctor`: it fails
   on a role that bypasses row-level security and warns on an unverified TLS connection.

PayMesh never creates the database or its roles on its own: it only runs the migrations you start.

## Configuration essentials

Full list: [configuration reference](../reference/configuration.md). Environment variables
override `paymesh.yaml`; startup fails closed on invalid configuration.

| Variable | Production guidance |
|---|---|
| `PAYMESH_ENVIRONMENT_MODE` | `production` (default). `development` enables the sandbox by default and permits an `http://` public URL. |
| `PAYMESH_DATABASE_URL` | PostgreSQL 15+ DSN for the application role (not a superuser, no `BYPASSRLS`; migrations run as a separate owner role, see [database roles](../operations/database-roles.md)), with `sslmode=verify-full` unless the database is on the same host. Production refuses an unverified remote connection (`PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS`, see [TLS to PostgreSQL](../operations/database-roles.md#tls-to-postgresql)) |
| `PAYMESH_PUBLIC_BASE_URL` | External HTTPS URL |
| `PAYMESH_KEK_PROVIDER` / `PAYMESH_MASTER_KEY_FILE` | `file` with a 32-byte key file, mode `0400`, owned by the service user; or `vault_transit` |
| `PAYMESH_SECRET_PEPPER` | Required in production. Server pepper for API key verifiers and dashboard passwords (at least 32 random bytes, base64). Back it up, and change it only with `PAYMESH_SECRET_PEPPER_PREVIOUS` ([rotating the secret pepper](../operations/pepper-rotation.md)): without it every API key stops working. |
| `PAYMESH_EMAIL_TRANSPORT`, `PAYMESH_EMAIL_FROM`, `PAYMESH_SMTP_*` | `smtp` with your relay. Without it nobody can reset a password themselves or hears about changes to their account ([e-mail settings](../reference/configuration.md#e-mail-and-security-keys)) |
| `PAYMESH_SANDBOX_ENABLED` | `false` in production |
| `PAYMESH_TRUSTED_PROXIES` | Your proxy CIDRs only |
| `PAYMESH_SESSION_SECURE_COOKIE` | `true` (automatic when the public URL is HTTPS) |

## Keys and secrets

PayMesh encrypts provider credentials and webhook secrets with per-tenant data keys wrapped by a
key-encryption key (KEK) that never enters the database:

| KEK provider | Edition | Notes |
|---|---|---|
| Local master key file (`file`) | Community | Default. 32 bytes, mode `0400`. |
| Environment variable (`env`) | Community | Containers; discouraged on shared hosts |
| HashiCorp Vault / OpenBao Transit (`vault_transit`) | Community | KEK never leaves Vault |
| AWS KMS, GCP KMS, Azure Key Vault, PKCS#11 | Enterprise / Cloud | |

**Back up the master key separately from database backups.** A database backup is useless without
the key, and a backup that contains both defeats the encryption. A restore drill must use both.
Rotate data keys with `paymesh keys rotate-dek --all`: fields are re-encrypted and retired keys
destroyed. To change the KEK, configure the new master key and run
`paymesh keys rewrap --old-master-key-file <previous key>`, which re-wraps every data and lookup
key and the audit key. Backups made before the change stay encrypted under the previous key: keep it in the secret
store for as long as you retain those backups (30 days by default), and restore them with
`paymesh backup restore --old-master-key-file <previous key>`. `paymesh keys reindex-lookups --all --rotate` replaces the keys behind e-mail and phone
search hashes (see the [threat model](../security/threat-model.md), "Key hierarchy and rotation").
Replace `PAYMESH_SECRET_PEPPER` with the procedure in
[rotating the secret pepper](../operations/pepper-rotation.md); `paymesh keys pepper-status` shows
what still depends on the old one.

## Operations

- Health: `/health/live` (process up), `/health/ready` (DB reachable, migrations at the expected
  version, master key loaded), `/health/details` (admin only).
- Metrics: Prometheus at `/metrics` ([metric reference](../reference/metrics.md)); traces via
  `PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT`; structured JSON logs with secrets and PII redacted.
- `paymesh doctor` checks the configuration, an `https` public base URL, the master key file
  permissions, database reachability, pending migrations, clock skew against the database, the
  key-encryption key and the stored data keys, the secret pepper, and that webhook delivery to
  private networks is off. It also warns about the server items of the go-live report (a public
  https address, production mode, e-mail, the sandbox, outside monitoring). It does not test connections to providers
  or TLS. Run it after every install and upgrade.
- Outside monitoring: set `PAYMESH_HEARTBEAT_URL`, and a worker pings that monitor every minute while
  it keeps up, so you hear when the server, the database or the workers stop
  ([alerts](alerts.md#outside-monitoring)). The Helm chart wires it with `heartbeat.enabled`
  (Secret key `heartbeat-url`).
- `paymesh go-live` prints the [go-live report](going-live-checklist.md#start-with-the-automatic-check)
  of the account of a live secret key and exits 3 while something must be fixed (`--strict`: also
  while something is worth fixing), so a deploy pipeline can stop before live traffic.
- Backups: `paymesh backup create` writes an encrypted `pg_dump` archive (AES-256-GCM under a
  per-backup key wrapped by the master key; there is no unencrypted mode), and `paymesh backup
  verify --scratch-database-url` runs the restore drill that makes it valid. Restoring needs the
  master key that was active when the backup was taken and the pepper. See
  [backup and restore](../operations/backup-restore.md); invariants after restore with
  `paymesh verify invariants`.
- Audit log: every event is hash-chained to the previous one and signed with an HMAC under the
  audit key, a random key wrapped by the master key (so a database administrator cannot re-sign
  a rewritten chain). `paymesh audit verify` checks the links, the row hashes and the MACs; it
  needs the master key (the full configuration), and exits 1 on any problem. Events from before
  the upgrade that introduced MACs are reported as legacy rows and are covered by the first
  signed event after them. Deleting the newest events leaves a valid shorter chain: anchors kept
  outside the database detect that. `paymesh audit anchor` prints the head of the chain as JSON
  (`seq`, `hash`, `mac`, `created_at`), and the worker logs an `audit anchor` line with the
  same values (hash and MAC as 16-digit prefixes) every hour, so shipped logs keep one. Save
  either in a file and run `paymesh audit verify --anchor <file>`: the anchored event must still
  be in the chain, unchanged.
- Locked-out users: with e-mail on, users reset their own password. `paymesh users
  password-reset-link --email <address>` prints a one-time link for servers without e-mail, and
  `paymesh users reset-mfa --email <address>` removes every second factor of a user who lost
  them all. Check who is asking first, over a channel you already trust. Both are audited.
- Upgrades: [upgrading](upgrading.md).
- Incidents: [runbooks](../operations/runbooks/README.md). SLO guidance:
  [SLOs](../operations/slo.md).
- Run NTP on every host; clock skew breaks webhook signature verification.
- Restrict egress to your providers' hosts (each adapter manifest declares its `egress_hosts`).

## Telemetry

PayMesh sends no telemetry. `PAYMESH_TELEMETRY` accepts `on` or `off` (default `off`), but this
release has no telemetry to turn on. Any future opt-in telemetry will be documented field by
field.
