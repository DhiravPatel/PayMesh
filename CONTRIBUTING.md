# Contributing to PayMesh

Thank you for helping. PayMesh moves money, so the bar for correctness is high. The process below is
designed to keep it that way without slowing you down.

By participating you agree to the [Code of Conduct](CODE_OF_CONDUCT.md). Report security issues privately as
described in [SECURITY.md](SECURITY.md), never in public issues.

## Ground rules

- **Discuss before large changes.** Open an issue (or a draft PR containing an ADR under `docs/adr/`) for new
  features, API changes, new dependencies or schema changes. Bug fixes and adapter mapping corrections can go
  straight to a PR.
- **The specification is the source of truth.** `docs/PayMesh_Specification.md` defines behaviour and
  `docs/dev/IMPLEMENTATION_NOTES.md` defines names. If your change disagrees with either, update the document
  in the same PR and explain why.
- **Never weaken failover safety.** Changes to `internal/failover`, `internal/statemachine` or adapter error
  classification must keep `make test-oracle` (the Appendix A oracle, TST-RTE-008) passing. Explain in the PR
  why the change cannot cause a double charge.
- **Module boundaries are enforced** by depguard in `.golangci.yml`:
  - `internal/` may import adapters only through `adapters/sdk` and `adapters/all`;
  - `adapters/` must not import `internal/`;
  - only `cmd/` may import `ee/`.
- **The Community build must not depend on `ee/`** (REQ-ED-001). CI deletes `ee/` and builds. Correctness,
  security and data-export features are never Enterprise-only (REQ-ED-002).

## Development setup

Requirements: Go (the version in `go.mod`), Node.js 20.19 or later (dashboard and checkout), Docker
(PostgreSQL for integration tests and the Compose stack), and optionally golangci-lint v2 and helm.

```sh
make build                   # bin/paymesh
make web                     # web/dashboard and web/checkout (embedded by `make build` when present)
make test                    # unit tests, race detector
docker run -d --name pm-pg -e POSTGRES_PASSWORD=postgres -p 5432:5432 postgres:16
make test-integration PAYMESH_TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable'
make test-oracle             # Appendix A failover oracle
make lint                    # go vet + golangci-lint (includes the depguard boundary rules)
make fuzz FUZZTIME=1m        # every Go fuzz target
make sdk-test                # server SDKs
make compose-up              # full local stack (see deploy/compose/README.md)
```

## Making a change

1. Fork, then branch from `main` (`fix/...`, `feat/...`, `adapter/<provider>-...`).
2. Write tests first where you can.
   - Integration tests use `internal/testdb`, which creates a throwaway database per test.
   - Adapter changes need fixture-based tests (`adapters/sdk/testkit`) and, for webhook parsing, a fuzz target.
3. Keep commits focused. Use [Conventional Commits](https://www.conventionalcommits.org/) messages, for example
   `fix(razorpay): map BAD_REQUEST_ERROR to invalid_request`. The release changelog is generated from them.
4. Sign off every commit (Developer Certificate of Origin, <https://developercertificate.org/>):
   `git commit -s`. By signing off, you certify that you have the right to submit the change under the
   Apache License 2.0.
5. Open a PR and fill in the template: what changed, why, how you tested it, and the spec sections or
   requirement IDs it touches (e.g. `REQ-WHO-003`).

CI must be green before review. It runs:

- build, vet and race tests;
- integration tests on PostgreSQL;
- golangci-lint, govulncheck, gosec and gitleaks;
- the build with `ee/` deleted;
- web and SDK tests;
- the OpenAPI and event schema checks;
- the Docker build and Trivy scan;
- Helm lint.

`go test ./tools/docscheck` (part of `make test`) keeps the documentation in step with the code. It
fails, naming file and line, on a broken relative link or heading anchor, a `PAYMESH_*` variable
that no code reads, a variable read by `internal/config` that `docs/reference/configuration.md`
does not document, a `paymesh <command> <subcommand>` the CLI does not have, or an event type
missing from the catalogue in `internal/webhooks`. It also fails when `api/events/` or
`api/openapi.yaml` lists different event types from the catalogue. The checked files are listed in
`tools/docscheck/docs_test.go`; `docs/PayMesh_Specification.md` is not checked.

## Specific kinds of change

| Change | Also update |
|---|---|
| Public API (request, response, error code) | `api/openapi.yaml`, `docs/reference/errors/` for new codes, the SDKs, and the changelog. Breaking changes need a new API version (`PayMesh-Version`). |
| Event payload or new event type | `internal/webhooks.EventTypes` (the catalogue), `api/events/<version>/<type>.json` and `index.json`, the `EventType` enum and `webhooks` section of `api/openapi.yaml` (all enforced by `tools/docscheck`), and the webhooks guide |
| Database schema | A new forward-only migration in `migrations/`. Never edit a released migration. Migrations must be safe to run while the previous version is serving (expand, then contract). |
| Configuration variable | `internal/config`, `docs/reference/configuration.md` (enforced by `tools/docscheck`), `deploy/compose/.env.example`, Helm `values.yaml` |
| Metric or alert | `docs/reference/metrics.md`, `deploy/compose/observability/prometheus/alerts.yml` (copied to `deploy/helm/paymesh/files/alerts.yml`), and the runbook it points to |
| New adapter | Follow `docs/guides/adapter-development.md`: manifest, capability declarations, status and error mapping tables, sandbox fixtures, fuzz target, and an entry in `adapters/all`. |

## Enterprise Edition (`ee/`)

Code under `ee/` is not Apache-2.0 (see [ee/LICENSE](ee/LICENSE)). Do not copy code from `ee/` into the rest
of the repository. Contributions to `ee/` need a separate contributor agreement; ask in an issue before you
start.

## Reviews and releases

- Every PR needs one maintainer approval.
- Changes to failover, idempotency, the state machines, crypto/vault, auth/RBAC, tenant isolation or
  migrations need two approvals.
- Maintainers squash-merge.
- Releases are cut from tags (`vX.Y.Z`) by `.github/workflows/release.yml`.
