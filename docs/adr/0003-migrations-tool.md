# ADR 0003: Embedded forward-only SQL migration runner

- Status: Accepted
- Date: 2026-12-04
- Spec: 02 §2.4 (Migrations: "`golang-migrate` (or Atlas OSS; choose one in ADR)"), 15 §15.5

## Context

Spec 02 §2.4 asks for versioned forward migrations using golang-migrate or Atlas OSS, to be chosen
in an ADR. Requirements from 15 §15.5 and 13 §13.5:

- Migrations are forward-only and follow expand, migrate, contract across at least two releases so
  mixed-version replicas work during rolling upgrades.
- `paymesh migrate up` takes an advisory lock; concurrent runs wait (Helm hook, several replicas,
  operators running it by hand).
- `paymesh migrate status`; `down-to <v>` only in development.
- `/health/ready` checks that migrations are at the expected version.
- One binary, minimal dependencies (ADR 0001, principle "simple first").

golang-migrate brings many database drivers and source adapters into the dependency graph (larger
attack surface for `govulncheck`), its own CLI conventions, and a "dirty" state model that needs
manual repair. Atlas OSS is a separate tool with its own schema language and licensing
considerations for some features.

## Decision

Implement a small migration runner inside the binary:

- SQL files in `migrations/` named `NNNN_description.up.sql` (forward only), embedded with
  `//go:embed`.
- A `schema_migrations` table records version, name, SHA-256 checksum of the file, applied_at and
  duration.
- `paymesh migrate up` acquires `pg_advisory_lock(<fixed PayMesh key>)` on a dedicated
  connection, applies pending migrations in order, each in its own transaction (statements that
  cannot run in a transaction, such as `CREATE INDEX CONCURRENTLY`, are marked by a header comment
  and run outside), then releases the lock. A second runner blocks on the lock and then finds
  nothing to do.
- Checksums of applied migrations are verified on every run; a changed file fails closed.
- `paymesh migrate status` prints applied and pending versions; the binary knows its expected
  version, which `/health/ready` compares.
- `paymesh migrate down-to <v>` exists but refuses in every mode (exit status 2): migrations are
  forward-only and no `.down.sql` files are kept. Rolling back means restoring the pre-upgrade
  backup and running the previous release.

## Consequences

- No extra dependency; migrations ship inside the signed binary and image, so the Helm
  pre-install/pre-upgrade Job and the Compose `migrate` service just run `paymesh migrate up`.
- The runner is PayMesh code that must be tested: integration tests apply all migrations to an
  empty database, re-run idempotently, run two runners concurrently, detect checksum drift, and
  upgrade from N-2 with seeded data (TST-OPS-006).
- Rollback is restore-plus-previous-binary or forward-fix, as 15 §15.5 already states.

## Alternatives considered

| Alternative | Why not |
|---|---|
| golang-migrate | Extra dependencies and CLI; dirty-state handling; still needs PayMesh-specific checks (checksums, expected version) |
| Atlas OSS | Separate tool and schema language; declarative diffing is not needed for hand-written forward migrations |
| goose | Similar trade-off to golang-migrate; fewer drivers but still an extra dependency |

## Compliance with the specification

**Deviation from the example tools in 02 §2.4**, which explicitly delegates the choice to an ADR.
All behaviour required by 15 §15.5 (forward-only, advisory lock, expand/migrate/contract) is kept.
