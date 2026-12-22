# ADR 0003: A PostgreSQL job queue with leases

- **Status:** Accepted
- **Date:** 2026-12-21

## Context

Ingestion must answer quickly and must not lose accepted telemetry. Processing
(normalizing, deduplicating, aggregating) can happen a moment later.

## Decision

- `POST /v1/telemetry/batches` validates, inserts one `telemetry_jobs` row, and returns **202 only
  after the insert commits**. `batch_id` is `UNIQUE`, so a producer retry is acknowledged
  (`"duplicate": true`) but not queued twice.
- Workers claim with `UPDATE … WHERE job_id = (SELECT … FOR UPDATE SKIP LOCKED LIMIT 1)`, taking a
  **lease**: a random `lease_token` and `lease_expires_at`. Expired leases are reclaimable.
- The worker writes spans/logs **and** marks the job done **in one transaction**. `Complete`
  requires the caller's `lease_token`, so a worker that stalled past its lease cannot finish a job
  someone else reclaimed (`ErrLeaseLost` → rollback).
- Raw writes are idempotent (`ON CONFLICT DO NOTHING` on `trace_id+span_id` and `event_id`).
- Metric windows are **recomputed from raw spans** for every window a batch touches. A
  per-window `pg_advisory_xact_lock` serializes concurrent recomputes; without it two workers can
  each miss the other's uncommitted spans and the last write wins with a low count
  (`TestOverlappingWindowWritesDoNotLoseCounts` fails without the lock).
- Failures retry with exponential backoff (1s … 60s) up to `max_attempts` (5), then `failed`.
  A job that kills its worker never reports a failure, so reclaiming an expired lease also counts
  as an attempt and stops at the same limit.
- Back-pressure: once `MAX_PENDING_JOBS` are pending, ingestion returns `503` with `Retry-After`.

## Guarantees

At-least-once processing with idempotent effects. Not exactly-once delivery: the producer's
in-memory buffer can still lose data if a demo service crashes before shipping.

## Alternatives

- **Redis Streams:** consumer groups and pending-entry reclaim map closely to this design. It adds
  a component and splits the "write + ack" into two systems that cannot share a transaction.
  A good comparison exercise later.
- **Process synchronously in the request:** simpler, but a slow database stalls every producer.
