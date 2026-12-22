# PayMesh with Docker Compose

Single-host deployment: PostgreSQL 16, a one-shot `migrate` service and PayMesh in `all` mode (API and
worker in one process). Optional components are compose profiles. This is the fastest way to a working
sandbox, and it is a reasonable small production setup behind TLS (`--profile caddy`). For more
replicas, use the [Helm chart](../helm/paymesh). For bare metal, use the [systemd units](../systemd).

Requirements: Docker Engine 24+ with Compose v2.20+ (or Docker Desktop), `openssl`, `curl`, and about
1 GiB of free RAM. On the first `up`, the image is built from source, which takes a few minutes. To skip
that build, see [Using a release image](#using-a-release-image).

## First sandbox payment in under 10 minutes

### 1. Configure and start (about 3 minutes, plus the first build)

```sh
git clone https://github.com/DhiravPatel/PayMesh.git paymesh && cd paymesh/deploy/compose
cp .env.example .env
mkdir -p secrets && openssl rand -out secrets/master.key 32 && chmod 0400 secrets/master.key
sudo chown 65532:65532 secrets/master.key   # Linux hosts only (container runs as UID 65532)
docker compose up -d                        # postgres -> migrate -> db-roles -> paymesh :8080
```

From the repository root, `make compose-up` does the same steps for you. It creates `secrets/master.key`
when the file is missing. When `.env` is missing, it creates it from `.env.example` with a freshly
generated `PAYMESH_SECRET_PEPPER`, `POSTGRES_PASSWORD` and `POSTGRES_APP_PASSWORD`. Then it runs
`docker compose up -d`. With the manual steps above, replace those three example values in `.env`
before anything other than your own machine can reach the stack.

Startup order is enforced with health checks:

| Service | What it does | Ready when |
|---|---|---|
| `postgres` | PostgreSQL 16, data in the `postgres-data` volume | `pg_isready` succeeds |
| `migrate` | `paymesh migrate up` (forward-only, advisory-locked) as the schema owner `POSTGRES_USER`, then exits | exits 0 (`service_completed_successfully`) |
| `db-roles` | [postgres/paymesh-app-role.sh](postgres/paymesh-app-role.sh): creates or updates `POSTGRES_APP_USER` (NOSUPERUSER, NOBYPASSRLS, not the owner) and grants it data privileges only, then exits | exits 0 |
| `paymesh` | `paymesh serve all` on `127.0.0.1:8080`, connected as `POSTGRES_APP_USER` | `paymesh healthcheck` (GET `/health/live`) succeeds |

PayMesh never connects as the database superuser: PostgreSQL does not apply row-level security (tenant isolation)
to a superuser, and a superuser or table owner can switch off the append-only audit triggers. See
[docs/operations/database-roles.md](../../docs/operations/database-roles.md).

Check it:

```sh
docker compose ps                                  # migrate "exited (0)", paymesh "healthy"
curl -fsS http://localhost:8080/health/ready       # 200 once DB, migrations and master key are OK
```

### 2. Create a tenant and test keys (1 minute)

```sh
docker compose exec paymesh paymesh init --tenant-name "Demo Store" --admin-email admin@example.com
#   prints tenant ID, sk_test_..., pk_test_..., dashboard URL and a generated admin password (shown once)
export PAYMESH_SECRET_KEY=sk_test_...
```

The secret key and the password are shown only once, so store them now. The dashboard is at <http://localhost:8080/dashboard/>.

### 3. Create a payment (1 minute)

```sh
curl -X POST http://localhost:8080/v1/payments -H "Authorization: Bearer $PAYMESH_SECRET_KEY" \
  -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \
  -d '{"amount":250000,"currency":"INR","order_id":"order_12345","payment_method":{"type":"upi","upi":{"flow":"intent"}},"return_url":"https://merchant.example/payment-result"}'
```

The response is a payment `pay_...` in `requires_customer_action`, with a `checkout_url`. On Linux without
`uuidgen`, use `cat /proc/sys/kernel/random/uuid`.

### 4. Complete it in the sandbox (1 minute)

1. Open the `checkout_url` from the response in a browser. The hosted checkout page opens in test mode.
2. Click **Open the sandbox simulator**, then **Approve**. The browser then goes to the payment's `return_url`
   (`merchant.example` does not exist, so an error page there is expected).
3. A few seconds later, check the result:

```sh
curl -s http://localhost:8080/v1/payments/pay_... -H "Authorization: Bearer $PAYMESH_SECRET_KEY"
# "status": "succeeded"
```

Next: [docs/quickstart.md](../../docs/quickstart.md) covers the same call from the SDKs and receiving webhooks on
localhost. [docs/guides/sandbox.md](../../docs/guides/sandbox.md) lists the magic amounts. For example,
`250008` simulates a provider outage and failover.

## Profiles

Enable optional components with `--profile` (repeatable) or `COMPOSE_PROFILES=observability` in `.env`.

| Profile | Services | Ports (host) | Also set in `.env` |
|---|---|---|---|
| `redis` | `redis` 7. This release does not use it: PostgreSQL holds queues and shared state, and PayMesh only logs that `PAYMESH_REDIS_URL` is ignored | none | `PAYMESH_REDIS_URL=redis://redis:6379/0` |
| `rabbitmq` | `rabbitmq` 3.13. This release does not use it: PayMesh only logs that `PAYMESH_RABBITMQ_URL` is ignored | `127.0.0.1:15672` (management UI) | `PAYMESH_RABBITMQ_URL=amqp://paymesh:<pw>@rabbitmq:5672/` |
| `observability` | `prometheus` (scrapes `paymesh:8080/metrics`, loads [alerts](observability/prometheus/alerts.yml)), `grafana` (PayMesh dashboard provisioned), `jaeger` (OTLP 4317/4318) | `127.0.0.1:9090`, `127.0.0.1:3000`, `127.0.0.1:16686` | `PAYMESH_OTEL_EXPORTER_OTLP_ENDPOINT=http://jaeger:4318` |
| `caddy` | `caddy` 2.8 with [../caddy/Caddyfile](../caddy/Caddyfile): TLS, default security headers, body limits, SSE pass-through, `/metrics` and `/health/details` blocked, secrets removed from access logs | `80`, `443` (TCP and UDP) | `PAYMESH_DOMAIN`, `PAYMESH_PUBLIC_BASE_URL=https://<domain>`. The session cookie is then `Secure`, and PayMesh trusts `X-Forwarded-*` from Caddy's fixed address (`PAYMESH_PROXY_IP`) only. |

```sh
docker compose --profile observability up -d     # Grafana: http://localhost:3000 (GRAFANA_ADMIN_* in .env)
docker compose --profile caddy up -d             # https://$PAYMESH_DOMAIN
```

After changing `PAYMESH_*` values in `.env`, run `docker compose up -d` again to recreate `paymesh`.

## Going beyond the sandbox

Before you accept real payments on a Compose install, work through
[docs/guides/going-live-checklist.md](../../docs/guides/going-live-checklist.md). At a minimum:

- Set `PAYMESH_ENVIRONMENT_MODE=production` and `PAYMESH_SANDBOX_ENABLED=false`, and use HTTPS (`--profile caddy` or
  your own proxy, [../nginx/paymesh.conf](../nginx/paymesh.conf)).
- Production mode refuses a database connection that does not verify the server certificate. The bundled `postgres`
  container is reached without TLS, on the private Compose network only: either set
  `PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false` in `.env`, or point `PAYMESH_DATABASE_URL` (in `docker-compose.yml`) at an
  external database with `sslmode=verify-full`
  ([TLS to PostgreSQL](../../docs/operations/database-roles.md#tls-to-postgresql)).
- Replace `POSTGRES_PASSWORD`, `POSTGRES_APP_PASSWORD`, `RABBITMQ_PASSWORD`, `GRAFANA_ADMIN_PASSWORD` and the public
  development `PAYMESH_SECRET_PEPPER` (`openssl rand -base64 32`; production mode refuses to start with the published
  value). Change the pepper before you create API keys: replacing it later needs a
  [rotation](../../docs/operations/pepper-rotation.md) with the old value in `PAYMESH_SECRET_PEPPER_PREVIOUS`.
- Back up `secrets/master.key` and the pepper separately from database backups. Without the master key, stored
  provider credentials and webhook secrets cannot be recovered. See
  [docs/operations/backup-restore.md](../../docs/operations/backup-restore.md).
- Keep `PAYMESH_BIND=127.0.0.1` unless a firewall or proxy is in front of the port. Never expose `/metrics` publicly;
  set `PAYMESH_METRICS_TOKEN` when anything other than Prometheus can reach the port.
- Set `PAYMESH_HEARTBEAT_URL` to a check at Healthchecks.io, Better Stack or Cronitor, so you hear when the host,
  PostgreSQL or PayMesh stops ([outside monitoring](../../docs/guides/alerts.md#outside-monitoring)).
- Run `docker compose exec paymesh paymesh doctor`: it fails when PayMesh connects as a superuser or a `BYPASSRLS`
  role and warns about the remaining items above.

Upgrades: change `PAYMESH_IMAGE` to the new version, take a backup, then run
`docker compose pull && docker compose up -d`. The `migrate` and `db-roles` services run before the new `paymesh`
container starts. See [docs/guides/upgrading.md](../../docs/guides/upgrading.md).

## Upgrading an installation created before the application role

Earlier versions of this stack connected PayMesh as `POSTGRES_USER`, the superuser the postgres image creates, so
row-level security and the audit triggers did not apply to it. The stack now runs migrations as that owner and
PayMesh as a separate restricted role, and uses a fixed network so it can trust Caddy alone. Your data stays where
it is; the role and its grants are created on the next `up`:

1. Take a backup ([docs/operations/backup-restore.md](../../docs/operations/backup-restore.md#docker-compose)).
2. Add to `.env` (compare with `.env.example`):
   ```sh
   POSTGRES_APP_USER=paymesh_app
   POSTGRES_APP_PASSWORD=<openssl rand -hex 24>
   ```
   Remove `PAYMESH_SESSION_SECURE_COOKIE=false` if it is there (the default follows the scheme of
   `PAYMESH_PUBLIC_BASE_URL`), and empty `PAYMESH_TRUSTED_PROXIES` unless you set it for a proxy of your own.
3. Recreate the stack, which also recreates the network with its fixed subnet (volumes are kept):
   ```sh
   docker compose down && docker compose up -d
   ```
   `db-roles` creates the role, grants it data privileges on the existing tables and removes its right to change
   `audit_events`.
4. Check: `docker compose exec paymesh paymesh doctor` reports `ok  database role is subject to row-level security`.

Without `POSTGRES_APP_PASSWORD`, `docker compose up` stops with `set POSTGRES_APP_PASSWORD in .env`. If the default
subnet `172.28.80.0/24` is already used on your host, `up` fails with "Pool overlaps with other one on this address
space": set `PAYMESH_NETWORK_SUBNET` and `PAYMESH_PROXY_IP` (an address inside it) in `.env`.

## Using a release image

```sh
echo 'PAYMESH_IMAGE=ghcr.io/paymesh/paymesh:<version>' >> .env
docker compose pull paymesh migrate && docker compose up -d
```

Release images are signed with cosign (keyless) and come with a CycloneDX SBOM:

```sh
cosign verify ghcr.io/paymesh/paymesh:<version> \
  --certificate-identity-regexp 'https://github.com/paymesh/paymesh/.github/workflows/release.yml@.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `paymesh` restarts with `master key file ... permission denied` (Linux) | The container runs as UID 65532. Run `sudo chown 65532:65532 secrets/master.key` and keep mode `0400`. |
| `master key file ... must not be readable by group or others` | PayMesh refuses key files readable by group or others. Run `chmod 0400 secrets/master.key`. |
| Key file cannot be read on macOS or Windows (Docker Desktop) | File-sharing ownership mapping differs between Docker Desktop versions. Check that the file is mode `0400`. As a development-only fallback, set `PAYMESH_KEK_PROVIDER=env` and `PAYMESH_MASTER_KEY=<base64 of the key>` (`base64 < secrets/master.key`) in `.env`. |
| `master key must be 32 bytes` | The file must hold exactly 32 raw bytes (or their base64 or hex form). Regenerate it with `openssl rand -out secrets/master.key 32`. Only do this on a fresh install: existing encrypted data needs the original key. |
| `migrate` exits non-zero | Run `docker compose logs migrate`. A common cause is a `POSTGRES_PASSWORD` changed after the volume was created; the volume keeps the old password. For a throwaway install, `docker compose down -v` resets everything. |
| `set PAYMESH_SECRET_PEPPER in .env` | `.env` is missing. Run `cp .env.example .env`. |
| `set POSTGRES_APP_PASSWORD in .env` | `.env` predates the application role. See [Upgrading an installation created before the application role](#upgrading-an-installation-created-before-the-application-role). |
| `PAYMESH_SECRET_PEPPER: this is an example value published` | Production mode refuses the public placeholder pepper. Set your own (`openssl rand -base64 32`); this invalidates API keys created with the placeholder. |
| `paymesh` restarts with `permission denied for table ...` | `db-roles` did not run or failed: `docker compose logs db-roles`, then `docker compose up -d` again. |
| Port 8080 already in use | Set `PAYMESH_PORT=8081` (and `PAYMESH_PUBLIC_BASE_URL=http://localhost:8081`) in `.env`. |
| `PAYMESH_PUBLIC_BASE_URL: https is required in production` | Production mode needs an `https://` public URL. Use `--profile caddy` or keep `PAYMESH_ENVIRONMENT_MODE=development` for local sandboxes. |
| Webhook endpoint on your laptop is rejected | SSRF protection blocks private addresses. For local development only, set `PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS=true`, or use `paymesh listen --forward-to` (see the quick start). |
| Health details | Run `docker compose exec paymesh paymesh doctor`, or `curl -H "Authorization: Bearer <admin token>" localhost:8080/health/details`. |

Logs are structured JSON: `docker compose logs -f paymesh`. Run `docker compose down` to stop and keep data, or
`docker compose down -v` to delete every volume, including the database.
