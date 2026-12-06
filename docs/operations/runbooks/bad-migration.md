# Runbook: bad migration

A release's database migration fails or breaks the running application.

## Detection

- Migration job (Helm pre-upgrade hook / Compose `migrate` service / `paymesh migrate up`) exits
  non-zero.
- Errors right after a deploy: `PayMeshHigh5xxRate`, `/health/ready` 503 ("migrations at expected
  version" check fails), SQL errors in logs.

## Severity

SEV-1 if payment creation or webhook processing fails; SEV-2 if only admin features are affected.

## Immediate containment

1. **Halt the rollout.** Helm: the pre-upgrade hook failing stops the upgrade; do not
   `--no-hooks`. In SaaS, halt the cell-by-cell rollout.
2. Check state: `paymesh migrate status` (applied version, any partially applied migration).
3. Migrations take an advisory lock; never run a second `migrate up` concurrently by hand while
   one is running.
4. Keep old-version replicas serving if they still work: migrations are expand/migrate/contract
   across releases so N-1 code works with the N schema.

## Data to preserve

- Migration job logs, `paymesh migrate status` output, the failing SQL error.
- A database snapshot before any fix (`paymesh backup create`), if not already taken in the
  pre-upgrade step.

## Communication

- Internal incident channel; merchants if API errors are visible.

## Recovery

Follow the release notes for that version; they state whether the migration is backward
compatible.

1. **Forward-fix** (preferred): ship a patch release with a corrective forward migration.
   Migrations are forward-only; `paymesh migrate down-to <v>` exists only in development.
2. **Restore** (when the migration is not backward compatible and forward-fix is not possible):
   stop api and worker, restore the pre-upgrade backup (`paymesh backup restore`), deploy the
   previous binary, start. Then resolve unknowns created around the window
   (`POST /v1/payments/{id}/sync`) and run reconciliation, because provider-side events after the
   backup point must be re-learned.
3. Verify: `paymesh migrate status`, `paymesh verify invariants`, `/health/ready`.

## Reconciliation

- After a restore, run reconciliation for every active connection from the backup point to now.

## Post-incident review

- Why did migration tests (upgrade from N-2 with seeded data, TST-OPS-006) not catch it?
- Was `paymesh backup create` + `paymesh doctor` run before upgrade (15 §15.5)?
