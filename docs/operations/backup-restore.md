# Backup and restore

PayMesh keeps all durable state in PostgreSQL, plus two secrets that live **outside** the
database: the master key (KEK for the credential vault) and the API key pepper
(`PAYMESH_SECRET_PEPPER`). A usable backup needs all three. `paymesh backup create` encrypts the
database backup under the master key, so without the master key that was active when it was
taken, the backup cannot even be opened. Spec references: 15 §15.6 (procedure), 15 §15.2
(RPO/RTO), 15 §15.8 (retention), 09 §9.1 (key hierarchy).

> A backup is not considered valid until a restore of it has been verified.

## What to back up

| Item | How | Where it must NOT be |
|---|---|---|
| PostgreSQL database | Continuous WAL archiving (pgBackRest or WAL-G) + daily full backup; or daily `pg_dump` for small installs | — |
| Master key (`PAYMESH_MASTER_KEY_FILE`, or the KMS/Vault key), **and every retired master key** still protecting a retained backup | Copy to a separate secret store (password manager, HSM, sealed offline media), access-controlled | **Not in the same backup set or bucket as the database.** A thief with both can open the backup and decrypt every provider credential. |
| `PAYMESH_SECRET_PEPPER`, **and every replaced pepper** until the backups taken before its [rotation](pepper-rotation.md) ended are gone | Same secret store as the master key | Not in the database backup |
| Configuration (`paymesh.yaml`, env files, Helm values) | Version control (without secrets) | — |
| Enterprise licence file | With configuration | — |

Encrypt all backups at rest (15 §15.6). `paymesh backup create` does this itself; WAL archives
and base backups must be encrypted by their tool (pgBackRest `repo1-cipher-type`, WAL-G
`WALG_LIBSODIUM_KEY`, below) or by the storage. Default retention: 30 days.

## Targets

| Objective | Self-hosted recommendation | Cloud |
|---|---|---|
| RPO | <= 5 min (WAL archiving with `archive_timeout` <= 60 s) | ~0 for committed transactions (synchronous standby) |
| RTO | <= 30 min | <= 30 min |

`pg_dump`-only installs have an RPO equal to the dump interval (typically 24 h); use WAL archiving
for anything beyond a small install.

## Procedures

### Built-in commands

The `backup` commands wrap `pg_dump` / `pg_restore`, which must be installed and match the
server's major version. They are suited to small and medium installs; use WAL archiving (below)
for point-in-time recovery. All three read the normal PayMesh configuration (`-config` or
`PAYMESH_*`): they need the master key.

```sh
# Encrypted custom-format dump plus paymesh-<ts>.dump.manifest.json
paymesh backup create --output /backups/paymesh-$(date -u +%Y%m%dT%H%M%SZ).dump

# Integrity: decrypt and authenticate every chunk, compare the checksum with the manifest and
# read the archive's table of contents (nothing is written to disk)
paymesh backup verify /backups/paymesh-20261204T020000Z.dump

# Restore drill (what makes a backup "valid"): restore into an EMPTY scratch database, then
# check the schema version, the domain invariants, the audit hash chain and that the configured
# master key opens every restored data key
paymesh backup verify /backups/paymesh-20261204T020000Z.dump \
  --scratch-database-url postgres://paymesh:...@scratch-db:5432/paymesh_restore_check

# Disaster recovery: restore into an EMPTY database (never over an existing one), same checks
paymesh backup restore /backups/paymesh-20261204T020000Z.dump \
  --database-url postgres://paymesh:...@new-db:5432/paymesh

# A backup taken before the master key was changed ('paymesh keys rewrap'): add the key that
# was active when it was taken
paymesh backup restore /backups/paymesh-20261104T020000Z.dump \
  --database-url postgres://paymesh:...@new-db:5432/paymesh \
  --old-master-key-file /secure/master-2026-11.key

paymesh verify invariants # domain invariants on the live database
paymesh doctor            # DB, migrations, key file permissions, clock skew, KEK
```

`create` streams `pg_dump --format=custom` straight into the encryption and writes
`<file>.<random>.partial` next to the target, mode `0600`; only a complete backup is renamed into
place (the manifest first, then the dump), and a failed or interrupted run removes its partial
files. There is no unencrypted mode. `verify` and `restore` decrypt into `pg_restore`'s standard
input, so no plaintext copy of the database is ever written to disk.

`restore` (and `verify --scratch-database-url`) authenticate the **whole** file before they touch
the target database: a wrong or missing key, a modified header, a modified, truncated or
reordered chunk, or a file that does not match its manifest stops the command with exit status 1
and the target untouched. pg_restore runs in a single transaction and is killed before it can
commit if the file changes while it is being restored.

Notes:

- The database password is passed to `pg_dump`/`pg_restore` through `PGPASSWORD`, never on the
  command line.
- PayMesh tables use forced row-level security. The commands run the tools with row security
  on and the application's system bypass (`PGOPTIONS=-c app.bypass_rls=on`), so the dump holds
  every tenant's rows. A plain `pg_dump` by the table owner fails with "query would be affected
  by row-level security policy"; use the same options when running the tools yourself.
- `pg_restore` reads the decrypted archive from a pipe, so it restores in one process: parallel
  restore (`pg_restore -j`) needs a seekable file and is not used. Restores of large databases
  belong to WAL archiving (below), not to `pg_dump`.
- The restore drill needs the same master key and `PAYMESH_SECRET_PEPPER` as production (plus
  `--old-master-key-file` for a backup from before a KEK change). If the keys cannot open the
  backup or the restored data keys, the drill fails: a database backup without its key cannot be
  restored.

Run `paymesh backup create` and `paymesh doctor` before every upgrade (15 §15.5).

#### Backup file format (paymesh-backup/2)

| Part | Content |
|---|---|
| Header | Magic `PMBACKUP`, format version 2, algorithm, chunk size (64 KiB), a random 32-byte salt, the KEK id, the per-backup file key wrapped by the KEK, and an HMAC-SHA256 over all of it |
| Body | The pg_dump archive in 64 KiB chunks, each sealed with AES-256-GCM (STREAM construction, as in age and Tink): the nonce is the chunk counter plus a final-chunk flag, the associated data binds the header hash, the chunk index and the flag |
| Keys | A fresh random 256-bit file key per backup, wrapped by the configured KEK (`file`/`env` master key or Vault Transit) exactly like tenant data keys; header and payload keys are derived from it with HKDF-SHA256 |

This detects a wrong key, header tampering, modified, reordered or dropped chunks, chunks
swapped in from another backup, truncation and appended data. Memory use is constant (one chunk).

The manifest (`<file>.manifest.json`) records `format` (`paymesh-backup/2`), `encryption`
(`AES-256-GCM-STREAM/HKDF-SHA256`), `kek_id`, `schema_version`, `created_at` and the `sha256` and
`size_bytes` of the **encrypted** file. It is informational: the header inside the file decides
the format and the key, and the cryptographic checks decide whether the file is intact. Keep the
manifest next to the file; `verify` and `restore` require it.

Backups written by earlier versions (`paymesh-backup/1`, a plain pg_dump archive) are still read,
with a warning that the file is unencrypted. Only the manifest checksum covers them, and whoever
can write the backup storage can rewrite that too. `verify` checks them. `restore`, and `verify
--scratch-database-url` (which restores them into the scratch database), refuse them unless you pass
`--allow-unencrypted-legacy`:
check where the file came from first. Restore-test them, then replace them with new encrypted
backups and delete them. A plain archive whose manifest says `paymesh-backup/2` is always refused.

#### Keys needed for a restore

| Backup taken with | Restore with |
|---|---|
| The current master key (same KEK id) | The normal configuration |
| A master key changed since with `paymesh keys rewrap` | The current configuration **plus** `--old-master-key-file <key active at backup time>`. The restored data keys are still wrapped by that old key: before running PayMesh on the restored database with only the current key, run `paymesh keys rewrap --old-master-key-file <same file>` against it (the restore prints this). |
| Vault Transit (`vault_transit:<key>`) | The same Transit key name. Transit key versions are handled by Vault: keep old versions decryptable (`min_decryption_version`) for as long as backups are retained. |

The error names the KEK id the backup needs (`local:<16 hex>` for a master key file; `paymesh
keys rewrap` prints the new id). **Master-key retention:** after a KEK change, keep the previous
master key in the secret store for at least the backup retention period (30 days by default),
and until a backup taken with the new key has passed a restore drill. Destroying it makes every
older backup unrecoverable.

### pg_dump (small installs)

Prefer `paymesh backup create`. A `pg_dump` you run yourself is **not encrypted**: encrypt it in
the same pipeline (for example `pg_dump ... | age -r <recipient> > paymesh.dump.age`) so the
plaintext never reaches the disk.

```sh
export PGOPTIONS="-c app.bypass_rls=on"   # forced row-level security: include every tenant
pg_dump --format=custom --no-owner --enable-row-security --file=paymesh-$(date -u +%Y%m%dT%H%M%SZ).dump "$PAYMESH_DATABASE_URL"
# restore into an empty database
pg_restore --no-owner --enable-row-security --single-transaction --dbname="$RESTORE_DATABASE_URL" paymesh-<timestamp>.dump
```

### pgBackRest (recommended)

```ini
# /etc/pgbackrest/pgbackrest.conf
[global]
repo1-path=/var/lib/pgbackrest
repo1-retention-full=30
repo1-cipher-type=aes-256-cbc
repo1-cipher-pass=<stored in your secret manager>
start-fast=y

[paymesh]
pg1-path=/var/lib/postgresql/16/main
```

```ini
# postgresql.conf
archive_mode = on
archive_command = 'pgbackrest --stanza=paymesh archive-push %p'
archive_timeout = 60
```

```sh
pgbackrest --stanza=paymesh stanza-create
pgbackrest --stanza=paymesh --type=full backup     # daily (cron/systemd timer)
pgbackrest --stanza=paymesh --type=diff backup     # optional, hourly
# point-in-time restore
pgbackrest --stanza=paymesh --type=time --target="2026-12-04 06:00:00+00" restore
```

### WAL-G (object storage)

```sh
export WALG_S3_PREFIX=s3://paymesh-backups/prod WALG_LIBSODIUM_KEY=<from secret manager>
# postgresql.conf: archive_command = 'wal-g wal-push %p'
wal-g backup-push /var/lib/postgresql/16/main       # daily
wal-g backup-fetch /var/lib/postgresql/16/main LATEST
# recovery: restore_command = 'wal-g wal-fetch %f %p', recovery_target_time = '...'
```

### Docker Compose

```sh
cd deploy/compose
# Unencrypted: encrypt in the pipeline (or run 'paymesh backup create' from a host with the
# PostgreSQL client tools, which encrypts)
docker compose exec -T postgres pg_dump -U paymesh --format=custom paymesh | age -r <recipient> > paymesh.dump.age
# master key is deploy/compose/secrets/master.key: copy it to your secret store, not next to the dump
```

Restore into a fresh stack: start only `postgres`, `pg_restore` into it as `POSTGRES_USER` (the
schema owner), then `docker compose up -d` with the **same** master key and pepper. `migrate`
brings the schema up to date and `db-roles` grants the application role
(`POSTGRES_APP_USER`) its privileges on the restored tables
([database roles](database-roles.md)).

### Kubernetes / Helm

- Prefer a managed PostgreSQL or an operator (CloudNativePG, Zalando, Crunchy) with built-in WAL
  archiving and PITR. The chart does not run PostgreSQL.
- The master key and pepper are in the Secret referenced by the chart (`master-key`,
  `secret-pepper`, or your `existingSecret`). Back that Secret up through your secret manager
  (External Secrets, Vault, SOPS), **not** through the same Velero/etcd backup as the database
  volume.
- Restore order: database, then Secret, then `helm upgrade --install` (the migration hook runs
  `paymesh migrate up`; it is a no-op if the restored schema is current).

## Restore procedure (any method)

1. Stop `api` and `worker` (no writes, no provider calls during restore).
2. Restore PostgreSQL into an **empty** cluster (point in time if available).
3. Install the master key and pepper that were active at the backup time (with `paymesh backup
   restore`, pass a master key replaced since with `--old-master-key-file`, then run `paymesh keys
   rewrap --old-master-key-file` on the restored database before step 4). If the pepper was
   replaced since, keep the current one and set the one of the backup time as
   `PAYMESH_SECRET_PEPPER_PREVIOUS` ([rotating the secret pepper](pepper-rotation.md)).
4. Start one process and check `paymesh migrate status` and `/health/ready`
   (ready requires DB, migration version and master key).
5. `paymesh verify invariants` must pass.
6. Start api and worker.
7. **Re-learn provider state after the restore point**: provider webhooks and events after the
   backup point are lost from PayMesh. The worker's status inquiries resolve attempts that were
   in flight; then run reconciliation for every active connection from the restore point to now
   (`POST /v1/admin/reconciliation/runs`) and review `missing_in_paymesh` and `status_mismatch`
   items. Payments created after the restore point exist only at providers and in the merchant's
   systems.
8. Verify the audit chain: `paymesh audit verify` (or `POST /v1/admin/audit/verify`).

## Weekly verified restore

Automate this (CI job, cron, Kubernetes CronJob); it is required by 15 §15.6 and TST-OPS-007.
For `paymesh backup` files, the built-in drill does it all (decrypt, authenticate, restore into
an empty scratch database, invariants, audit chain, key check):

```sh
set -euo pipefail
latest=$(ls -1t /backups/paymesh-*.dump | head -1)
createdb -h scratch-db -O paymesh paymesh_restore_check
paymesh backup verify "$latest" \
  --scratch-database-url "postgres://paymesh:...@scratch-db:5432/paymesh_restore_check" | tee drill.log
dropdb -h scratch-db paymesh_restore_check
```

For WAL-archive backups:

```sh
set -euo pipefail
# 1. restore the latest backup into a scratch PostgreSQL instance (never the production cluster)
pgbackrest --stanza=paymesh --pg1-path=/scratch/pgdata --delta restore   # or: wal-g backup-fetch / pg_restore
pg_ctl -D /scratch/pgdata -o "-p 55432" -w start
# 2. check it with the production master key (read from the secret store)
export PAYMESH_DATABASE_URL=postgres://paymesh@127.0.0.1:55432/paymesh
export PAYMESH_MASTER_KEY_FILE=/secure/master.key
paymesh migrate status
paymesh verify invariants
# 3. compare per-day row counts of payments, attempts and refunds with the source (TST-OPS-007)
pg_ctl -D /scratch/pgdata -w stop && rm -rf /scratch/pgdata
```

Record the result (date, backup ID, duration = measured RTO, invariant report) as release
evidence (17 §17.2 "backup/restore evidence").

## Retention defaults (15 §15.8)

Backups must keep data at least as long as the retention you promise; deleting expired data from
the live database does not delete it from older backups, so backup retention (30 days) bounds how
long deleted data persists.

| Data | Default retention |
|---|---|
| Payments, attempts, refunds, disputes | 10 years (legal review) |
| Customer PII | While active + 3 years, or until deletion request (anonymised) |
| Inbound provider payloads | 30 days (encrypted) |
| Provider request/response logs (redacted) | 30 days |
| API request logs | 7 days |
| Events | 30 days |
| Webhook delivery attempts | 30 days |
| Idempotency records | 30 days (`PAYMESH_IDEMPOTENCY_RETENTION`) |
| Audit events | 7 years, append-only |
| Reconciliation files | 2 years |
| Analytics rollups | 25 months |

## Key loss scenarios

| Lost | Effect | Recovery |
|---|---|---|
| Master key | Stored provider credentials and webhook secrets cannot be decrypted, and `paymesh backup` files encrypted under it cannot be opened at all | Live database: re-enter credentials for every connection (`rotate_credentials`) and rotate every webhook endpoint secret; payments data is unaffected. Backups under that key are lost: take a new backup with the current key and verify it |
| Pepper | Every API key and dashboard password keyed by it fails verification | Issue new API keys for every tenant; users reset their passwords. A pepper replaced by a [rotation](pepper-rotation.md) is needed again when you restore a backup from before it |
| Database | Everything | Restore from backup; reconcile from the restore point |
