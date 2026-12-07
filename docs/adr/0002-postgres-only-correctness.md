# ADR 0002: PostgreSQL is the only component required for correctness

- Status: Accepted
- Date: 2026-12-04
- Spec: REQ-ARC-001, REQ-ARC-002; 02 §2.3, §2.4, §2.8; 03 §3.9, §3.15; 07 §7.2

## Context

Payment correctness depends on durable, transactional state: idempotency records, the operation
journal written before every provider call (REQ-OP-001), state transitions with their events in
the same transaction (REQ-WHO-001), refund reservations under row locks (REQ-RFD-002), scheduled
status inquiries for unknown outcomes (06 §6.9.4) and job claiming that survives crashes. Optional
systems (Redis, RabbitMQ) are attractive for throughput but each one added to the correctness path
adds failure modes (lost messages, split-brain counters, eviction) and operational burden for
self-hosters.

## Decision

- PostgreSQL 15+ is the **system of record and the only required dependency**.
- All durable work is scheduled in PostgreSQL: the outbox (`outbox_events`), webhook deliveries,
  status-inquiry and reconciliation jobs, operations recovery. Workers claim rows with
  `SELECT ... FOR UPDATE SKIP LOCKED` in batches (default 100) with leases (60 s).
- In-memory timers only trigger checks of durable state (REQ-ARC-002).
- Redis 7+/Valkey (`PAYMESH_REDIS_URL`) is optional: rate-limit counters, health counters, routing
  cap counters. Its loss degrades only speed; counters fall back to PostgreSQL.
- RabbitMQ (`PAYMESH_RABBITMQ_URL`) is optional: fan-out of events from the outbox to merchant
  systems. The outbox remains the source of truth.
- Status in this release: neither is used. PayMesh reads `PAYMESH_REDIS_URL` and
  `PAYMESH_RABBITMQ_URL` only to log that they are ignored; PostgreSQL carries the queues and the
  state shared between replicas.
- Provider registry caches are invalidated with PostgreSQL `LISTEN/NOTIFY`.
- Domain invariants (03 §3.15) are enforced by constraints, partial unique indexes and triggers
  where possible, not only by application code.

## Consequences

- A single-node install is `paymesh serve all` + PostgreSQL. Compose and Helm make Redis and
  RabbitMQ opt-in profiles/values (in this release PayMesh does not connect to them).
- Backups need only PostgreSQL plus the master key and pepper (see
  [backup and restore](../operations/backup-restore.md)).
- Throughput is bounded by PostgreSQL; hot tables are partitioned by month once volume warrants
  (16 §16.1); PgBouncer in transaction mode is supported.
- The scenario and chaos suites must pass with Redis and RabbitMQ absent, and with them killed
  mid-test.

## Alternatives considered

| Alternative | Why not |
|---|---|
| Kafka/RabbitMQ as the event backbone | Dual-write problem between DB and broker; extra required dependency |
| Redis for idempotency and locks | Not durable enough for money; eviction and failover can lose keys |
| Temporal/workflow engine for retries | Heavy dependency for self-hosters; PostgreSQL job tables suffice |

## Compliance with the specification

Implements REQ-ARC-001 and REQ-ARC-002 as written.
