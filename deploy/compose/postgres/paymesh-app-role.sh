#!/bin/sh
# Creates or updates the restricted database role the PayMesh server connects as
# (docs/operations/database-roles.md).
#
# PostgreSQL does not apply row-level security to superusers or BYPASSRLS roles, and a table
# owner can switch off FORCE ROW LEVEL SECURITY and drop the append-only audit triggers. So the
# schema belongs to POSTGRES_USER, which only `paymesh migrate up` uses, and `paymesh serve`
# connects as POSTGRES_APP_USER: LOGIN NOSUPERUSER NOBYPASSRLS, not the owner and not a member
# of it, with data privileges only (no DDL, no TRUNCATE, no UPDATE or DELETE on audit_events, no
# DELETE on audit_keys).
#
# Idempotent. Compose runs it (service db-roles) after every `migrate` and before `paymesh`
# starts, so fresh and existing installations converge and new tables get their grants. By hand, as the schema owner or a superuser:
#   PGHOST=db PGUSER=paymesh PGPASSWORD=... PGDATABASE=paymesh POSTGRES_APP_PASSWORD=... sh paymesh-app-role.sh
set -eu

owner="${POSTGRES_USER:-${PGUSER:-paymesh}}"
database="${POSTGRES_DB:-${PGDATABASE:-paymesh}}"
app="${POSTGRES_APP_USER:-paymesh_app}"
: "${POSTGRES_APP_PASSWORD:?set POSTGRES_APP_PASSWORD (password of the PayMesh application role) in .env}"

if [ "$app" = "$owner" ]; then
  echo "paymesh-app-role: POSTGRES_APP_USER must differ from the schema owner ($owner)" >&2
  exit 1
fi

# Values reach SQL only through psql variables (:'name' quotes a literal), never by shell
# interpolation into the statements. The password is read from the environment (\getenv, psql 15
# or later), not passed on the command line where `ps` would show it.
export POSTGRES_APP_PASSWORD
psql -X -q -v ON_ERROR_STOP=1 --username "$owner" --dbname "$database" \
  -v app="$app" -v owner="$owner" -v db="$database" <<'SQL'
\getenv app_password POSTGRES_APP_PASSWORD
SELECT format('CREATE ROLE %I LOGIN', :'app')
 WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'app') \gexec
-- Applied on every run, so a role created earlier with other attributes is restricted again.
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD %L',
              :'app', :'app_password') \gexec
-- Membership in the owner role would hand back the owner's rights (SET ROLE).
SELECT format('REVOKE %I FROM %I', :'owner', :'app')
 WHERE pg_has_role(:'app', :'owner', 'MEMBER') \gexec

SELECT format('GRANT CONNECT ON DATABASE %I TO %I', :'db', :'app') \gexec
SELECT format('GRANT USAGE ON SCHEMA public TO %I', :'app') \gexec
-- Data privileges on the existing tables and, through default privileges, on every table and
-- sequence later migrations create as the owner.
SELECT format('GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO %I', :'app') \gexec
SELECT format('GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO %I', :'app') \gexec
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO %I',
              :'owner', :'app') \gexec
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO %I',
              :'owner', :'app') \gexec
-- audit_events is append-only (09 §9.4): the application inserts and reads, nothing else. The
-- migration history is read-only for it.
SELECT format('REVOKE UPDATE, DELETE, TRUNCATE ON audit_events FROM %I', :'app')
 WHERE to_regclass('public.audit_events') IS NOT NULL \gexec
-- Audit keys are re-wrapped in place (`paymesh keys rewrap`) but never deleted (migration 0011).
SELECT format('REVOKE DELETE, TRUNCATE ON audit_keys FROM %I', :'app')
 WHERE to_regclass('public.audit_keys') IS NOT NULL \gexec
SELECT format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON schema_migrations FROM %I', :'app')
 WHERE to_regclass('public.schema_migrations') IS NOT NULL \gexec
SQL

echo "paymesh-app-role: role $app ready on database $database (schema owner $owner)"
