# Database roles and connection security

PayMesh isolates tenants with PostgreSQL row-level security: every tenant table has
`FORCE ROW LEVEL SECURITY` and a policy that admits only the tenant and environment of the
current transaction (16 §16.2). The audit log is append-only: triggers reject `UPDATE`, `DELETE`
and `TRUNCATE` on `audit_events`, and audit keys are never deleted (09 §9.4).

PostgreSQL does not apply these protections to every role:

- A **superuser** or a role with **`BYPASSRLS`** skips row-level security, so one injected or
  mistaken query can read and change every tenant's data. A superuser can also disable the audit
  triggers.
- The **owner** of the tables can turn row-level security off (`ALTER TABLE ... NO FORCE ROW
  LEVEL SECURITY`), drop the triggers and grant itself back any privilege that was revoked.

PayMesh therefore uses two roles:

| Role | Used by | Attributes and privileges |
|---|---|---|
| Schema owner (for example `paymesh`) | `paymesh migrate up`, `paymesh backup restore` | Owns the schema objects; runs the DDL in migrations. Should not be a superuser either. |
| Application role (`paymesh_app`) | `paymesh serve` (api and worker), `paymesh init`, `paymesh doctor`, `paymesh backup create`, `paymesh keys`, every other command | `LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION`; not the owner and not a member of it; `SELECT, INSERT, UPDATE, DELETE` on tables and `USAGE, SELECT` on sequences; no `UPDATE`, `DELETE` or `TRUNCATE` on `audit_events`, no `DELETE` or `TRUNCATE` on `audit_keys`, read-only `schema_migrations`; no `CREATE` on the schema. |

Name the application role `paymesh_app`: migrations that revoke privileges (0001, 0011) revoke
them from a role of that name when it exists.

`paymesh doctor` checks the role it connects as:

| Check | Result |
|---|---|
| database role is subject to row-level security | **FAIL** when the role is a superuser or has `BYPASSRLS`. In production `paymesh serve` also logs this at `ERROR` on every start (it still starts, so an existing installation keeps running while you fix it). |
| database role does not own the PayMesh tables | warning when the role owns `audit_events` (directly or through membership) |
| database connection verifies the server certificate | warning, see [TLS](#tls-to-postgresql) |

## Docker Compose

`deploy/compose` sets this up automatically. `postgres` creates `POSTGRES_USER` (the schema
owner); `migrate` runs as the owner; `db-roles` runs
[`postgres/paymesh-app-role.sh`](../../deploy/compose/postgres/paymesh-app-role.sh), which
creates or updates `POSTGRES_APP_USER` (default `paymesh_app`) with the attributes and privileges
above; `paymesh` then connects as `POSTGRES_APP_USER`. The script is idempotent and runs on every
`docker compose up`, after `migrate`, so tables added by an upgrade get their grants.
Set `POSTGRES_APP_PASSWORD` in `.env`: Compose refuses to start without it.

Installations created before the application role existed: follow
[Upgrading an installation created before the application role](../../deploy/compose/README.md#upgrading-an-installation-created-before-the-application-role).

## Kubernetes (Helm)

Create the application role once, as the owner or an administrator ([SQL](#sql)). On a new
database the tables do not exist yet: run the `CREATE ROLE`, `GRANT` and `ALTER DEFAULT
PRIVILEGES` statements before the first install, so the tables the migration Job creates are
granted to the role, and the three `REVOKE` statements after it. Then give the chart two database
URLs:

- `secrets.databaseUrl`: the application role. The api and worker pods use it.
- `secrets.migrationDatabaseUrl`: the schema owner, stored as Secret key `migration-database-url`
  and used only by the migration Job.

With `secrets.existingSecret`, add the key `migration-database-url` to that Secret and set
`migrations.databaseUrlKey: migration-database-url`. Without a separate migration URL the Job
and the pods share one role, and the chart's install notes say so.

## systemd

`/etc/paymesh/paymesh.env` holds the application role's URL. Put the owner's URL in
`/etc/paymesh/paymesh-migrate.env`, which only `paymesh-migrate.service` reads (it is read after
`paymesh.env`, so it wins). Make it `root:root` mode `0600`: systemd reads environment files
before switching to the `paymesh` user, and the api and worker units also make the file
inaccessible (`InaccessiblePaths=`).

```sh
# /etc/paymesh/paymesh-migrate.env
PAYMESH_DATABASE_URL=postgres://paymesh:CHANGE_ME_OWNER@db.internal:5432/paymesh?sslmode=verify-full&sslrootcert=system
```

## SQL

Run as the schema owner (`paymesh` below) after `paymesh migrate up`, in the PayMesh database.
Creating a role needs `CREATEROLE`; on a managed service (Amazon RDS, Cloud SQL, Azure Database)
the administrative user has it. Choose the password with a password generator and keep it out of
shell history.

```sql
CREATE ROLE paymesh_app LOGIN PASSWORD 'CHANGE_ME'
  NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION;
GRANT CONNECT ON DATABASE paymesh TO paymesh_app;
GRANT USAGE ON SCHEMA public TO paymesh_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO paymesh_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO paymesh_app;
-- Tables and sequences that later migrations create as the owner.
ALTER DEFAULT PRIVILEGES FOR ROLE paymesh IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO paymesh_app;
ALTER DEFAULT PRIVILEGES FOR ROLE paymesh IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO paymesh_app;
-- Append-only audit log, undeletable audit keys, read-only migration history.
REVOKE UPDATE, DELETE, TRUNCATE ON audit_events FROM paymesh_app;
REVOKE DELETE, TRUNCATE ON audit_keys FROM paymesh_app;
REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON schema_migrations FROM paymesh_app;
```

The Compose script does the same and can be run by hand with psql 15 or later:
`PGHOST=db.internal PGUSER=paymesh PGPASSWORD=... PGDATABASE=paymesh POSTGRES_APP_PASSWORD=... sh deploy/compose/postgres/paymesh-app-role.sh`.
Run it, or the three `REVOKE` statements, again after an upgrade whose release notes add a
table with restricted privileges.

The schema owner should not be a superuser either: create it with `CREATE ROLE paymesh LOGIN
PASSWORD '...'` and `CREATE DATABASE paymesh OWNER paymesh`, as an administrator.

## Moving an existing installation to the application role

1. Take a backup (`paymesh backup create`) and keep the master key and pepper at hand
   ([backup and restore](backup-restore.md)).
2. Create the application role ([SQL](#sql)).
3. Point the migration step at the current URL (the owner) and `PAYMESH_DATABASE_URL` of the
   api and worker at the application role (Helm: `secrets.migrationDatabaseUrl`; systemd:
   `paymesh-migrate.env`).
4. Restart the api and worker, then run `paymesh doctor`: the role checks must be `ok`.
5. If requests fail with `permission denied for table ...`, a grant is missing: run the SQL
   again as the owner.

## Restore

`paymesh backup restore` creates tables, so it runs as the schema owner
(`PAYMESH_DATABASE_URL=<owner URL> paymesh backup restore ...`). Backups are taken with
`--no-privileges`, so a restore into a new database has no grants for the application role: run
the [SQL](#sql) (or, with Compose, `docker compose up -d`) before starting PayMesh.

## TLS to PostgreSQL

The default `sslmode` is `prefer`: it uses TLS when the server offers it, does not check the
server certificate, and falls back to plain text. `sslmode=require` encrypts but still accepts any
certificate, so an attacker on the network path can impersonate the database and read the
password and every query. Whenever the database is not on the same host (a Unix socket,
`localhost`, `127.0.0.1` or `::1`), use:

- `sslmode=verify-full&sslrootcert=system` for a server certificate from a public CA or a
  managed service whose CA is in the system trust store (the PayMesh container image includes
  the Mozilla CA bundle); or
- `sslmode=verify-full&sslrootcert=/path/to/ca.crt` for a private CA (Amazon RDS, Cloud SQL and
  Azure publish theirs). With Helm, mount the CA with `extraVolumes` and `extraVolumeMounts`.

`verify-ca` checks the chain but not the host name; prefer `verify-full`. `PGSSLMODE` and
`PGSSLROOTCERT` apply when the URL does not set the parameters.

In production PayMesh refuses to start, and `paymesh doctor` fails, when a remote database
connection does not verify the certificate (`PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS`, default `true`
in production and `false` in development, where it is only a warning). `paymesh migrate` still
runs. Set it to `false` only for a private network protected by other controls (for example a
service mesh with mutual TLS); doctor and the startup log then warn instead.

The Compose stack connects to its own `postgres` container on the internal network with
`sslmode=disable`; do not publish its port beyond `127.0.0.1`. Switching that stack to production
mode with the bundled database needs `PAYMESH_DATABASE_REQUIRE_VERIFIED_TLS=false`
([Compose README](../../deploy/compose/README.md#going-beyond-the-sandbox)).
