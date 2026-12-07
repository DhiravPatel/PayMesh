# ADR 0005: Hand-written parameterized pgx queries instead of sqlc

- Status: Accepted
- Date: 2026-12-04
- Spec: 02 §2.4 (SQL: "`pgx` v5 + `sqlc`"), REQ-SEC-005 ("All SQL through `sqlc` parameterized
  queries; no string-built SQL"), 12 §12.5.5 TST-TEN-003

## Context

The specification names sqlc for typed queries. sqlc generates Go code from SQL files at build
time. That adds a code-generation step and tool version that every contributor and CI job must
pin, generated files that must stay in sync with migrations, and friction for queries sqlc handles
poorly (dynamic filters on list endpoints such as `GET /v1/payments` with optional `status`,
`provider`, `created[gte]`, `amount[lte]` ... filters, `SKIP LOCKED` job claims, partition-aware
queries). The security intent of REQ-SEC-005 is that **no SQL is built from untrusted strings**;
sqlc is a means to that end.

## Decision

- Each module keeps its SQL in its own Go files (for example `internal/payments/model.go`) as Go
  string **constants** and literals, and calls pgx v5 with positional parameters (`$1`, `$2`,
  ...). Values are never interpolated into SQL text.
- Dynamic list filters are built from a fixed set of constant SQL fragments selected by code, with
  every value passed as a parameter; column names and sort orders come from allowlists, never
  from request input.
- Every query on a tenant-owned table takes `tenant_id` and `environment` parameters
  (REQ-TEN-002), checked by the TST-TEN-003 test hook.
- Enforcement of REQ-SEC-005's intent:
  1. `gosec` rules G201 (SQL string formatting) and G202 (SQL string concatenation) enabled in
     `.golangci.yml`, run on every PR.
  2. A repository test (`go test`) scans non-test Go files for `fmt.Sprintf`, `+` concatenation or
     `strings.Builder` writes whose operands contain SQL keywords (`SELECT`, `INSERT`, `UPDATE`,
     `DELETE`, `WHERE`, `ORDER BY`) and fails unless the line carries a reviewed
     `// sql-fragment: constant` annotation for constant-only composition.
  3. Code review checklist item for store files.

## Consequences

- No code generation step; `go build ./...` is the whole build.
- Row scanning is hand-written (`pgx.CollectRows` with `pgx.RowToStructByName` helps); type
  mismatches are caught by integration tests against real PostgreSQL (testcontainers /
  `PAYMESH_TEST_DATABASE_URL`) rather than by the generator.
- The grep-style test can produce false positives; the annotation keeps exceptions explicit and
  reviewable.

## Alternatives considered

| Alternative | Why not |
|---|---|
| sqlc (spec) | Codegen step, weak support for dynamic filters, generated code churn |
| ORM (GORM, ent) | Hidden queries, harder to reason about locks and `SKIP LOCKED`, larger dependency surface |
| Query builder (squirrel) | Extra dependency; constant fragments plus parameters are enough |

## Compliance with the specification

**Deviation from 02 §2.4 and the literal text of REQ-SEC-005** (which name sqlc). The requirement's
intent, parameterized queries and no string-built SQL, is kept and enforced by gosec G201/G202 and
the repository test. REQ-SEC-005 should be reworded to "All SQL through parameterized queries; no
string-built SQL (enforced in CI)" when the specification is next revised.
