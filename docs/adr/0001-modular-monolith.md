# ADR 0001: Modular monolith in one Go binary

- Status: Accepted
- Date: 2026-12-04
- Spec: 02 §2.1, §2.9; REQ-ARC-003, REQ-ARC-004; 01 §1.3 principle 8

## Context

PayMesh must be easy to self-host (01 §1.8.1: `docker compose up` to first sandbox payment in
under 10 minutes), run the same core in Community, Enterprise and Cloud (principle 7), and keep
payment correctness reasoning in one place (state machine, operation journal, failover
procedure). The team is small (4-6 engineers). Microservices would add network failure modes
between components that must agree on payment state, plus distributed transactions or sagas for
what is today one PostgreSQL transaction (state change + outbox row, REQ-WHO-001).

## Decision

Build PayMesh as a **modular monolith**: one Go module (`github.com/paymesh/paymesh`), one binary
`paymesh` with modes `serve api`, `serve worker`, `serve all`, `migrate` and CLI commands.

- Core modules live under `internal/<module>` (payments, attempts, operations, statemachine,
  routing, health, risk, registry, refunds, mandates, disputes, webhooks, outbox, reconciliation,
  vault, analytics, audit, jobs, config, api, auth, tenant).
- Each module owns its tables and exposes a Go interface; no module reads another module's tables.
- Provider-specific code lives only under `adapters/<provider>` (REQ-ARC-004); the core reaches
  adapters only through `adapters/sdk` (contract) and `adapters/all` (registration).
- Enterprise code lives in `ee/` and is compiled only with `-tags enterprise` (REQ-ED-001).
- Boundaries are enforced in CI by depguard rules in `.golangci.yml` (REQ-ARC-003):
  - files under `internal/` may not import `github.com/paymesh/paymesh/adapters/...` except
    `adapters/sdk` and `adapters/all`;
  - files under `adapters/` may not import `github.com/paymesh/paymesh/internal/...` (Go's
    `internal` rule alone allows it, because `adapters/` is inside the module root);
  - nothing outside `cmd/` may import `github.com/paymesh/paymesh/ee/...`.
- A CI job deletes `ee/` and builds and tests the Community edition.

## Consequences

- One artifact to build, sign, scan and deploy; api and worker scale independently by running the
  same image with different modes.
- In-process calls between modules: no serialization, one transaction per state change.
- A later split into services stays possible because modules communicate through interfaces and
  own their tables.
- Risk: module boundaries erode inside one module tree. Mitigated by depguard rules, code review
  and table-ownership conventions; cross-module table access is a review blocker.
- A crash in one module (for example a panicking adapter) affects the process. Mitigated by panic
  recovery middleware and out-of-process plugins for untrusted adapters (05 §5.6).

## Alternatives considered

| Alternative | Why not |
|---|---|
| Microservices (payment, routing, webhook, recon services) | Distributed state for money correctness, more infrastructure for self-hosters, larger team needed |
| Go `plugin` package for adapters | Toolchain-matching and portability problems (05 §5.6); out-of-process gRPC plugins instead |
| Separate binaries for api and worker | No benefit over modes of one binary; more artifacts |

## Compliance with the specification

Matches 02 §2.1 and §2.9. depguard is one of the tools named by REQ-ARC-003.
