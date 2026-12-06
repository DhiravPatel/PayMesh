# Release evidence bundle

A PayMesh release is accompanied by an evidence bundle (spec 17 §17.2). `tools/evidence` builds it
and reports, item by item, what is present, passing, missing or supplied from outside.

## Producing the bundle

From a clean, committed checkout of the release commit:

```bash
export PAYMESH_TEST_DATABASE_URL=postgres://postgres@localhost:5432/paymesh_test   # admin DSN of a disposable server
make evidence EXTERNAL=/path/to/release-inputs
```

This runs `go run ./tools/evidence -run all -strict` and writes `dist/evidence/`:

| File | Contents |
|---|---|
| `README.md`, `evidence.json` | The checklist: one row per 17.2 item with status and files |
| `traceability.md`, `traceability.json` | Every specification test ID (`TST-*`) mapped to the tests that implement it, with the result of this run |
| `tests/*.json`, `tests/*.log` | `go test -json` output and logs per suite (unit + integration, oracle, scenario, chaos, conformance, E2E, static analysis) |
| `conformance/<adapter>.json` | `paymesh adapter test --suite offline --report` per adapter |
| `capability-matrix.md` | Provider capability matrix (11 §11.11) from declarations and conformance reports |
| `licences.md`, `licences.json` | Licences of every shipped Go module and production npm package |
| `docs/` | Known limitations and the rollback procedure for this release |
| `external/` | Evidence copied from `EXTERNAL` |
| `SHA256SUMS` | Checksums of every file in the bundle |

The command always writes the bundle. It exits 1 when a check fails (a suite it ran,
traceability, licences or the capability matrix), so nightly and local runs go red on a failing
test. `-strict` (release) also fails unless every item is `ok`, including the source commit and
external evidence. `make traceability` produces the matrix
alone without running tests.

## Evidence produced outside the command

Put these in the `EXTERNAL` directory before running:

| Directory | Contents | Source |
|---|---|---|
| `release/` | SBOMs, cosign signature bundles, SLSA provenance | Assets of the GitHub release built by `.github/workflows/release.yml` |
| `pentest/` | Penetration test summary; high and critical findings fixed | External tester (17.1 phase 12) |
| `load/` | k6 results for each 12 §12.6 profile, with hardware, configuration and dataset | `test/load/k6` against a production-like deployment |
| `backup/` | Output of the weekly restore drill (`paymesh backup verify --scratch-database-url`) | Production operations (15 §15.6) |

## Rules

- The bundle must come from a committed tree. A dirty tree or a missing commit fails the
  "Source commit" item.
- A capability counts as verified in the matrix only with a passing conformance report against
  the provider's **test account** (`--live-test-account`). Offline fixture runs verify the adapter
  code, not the provider.
- A test marked `t.Skip("GAP: ...")` is reported as a gap, never as passing.
- Licences: permissive licences pass; weak copyleft and unrecognised licences are listed for
  review; strong copyleft and source-available licences fail the Community build.
