# ADR 0002: OpenTelemetry instrumentation with a small JSON transport

- **Status:** Accepted. Transport superseded by [ADR 0004](0004-otlp-ingestion.md); the internal model still applies.
- **Date:** 2026-12-21

## Context

The demo services need real distributed traces: IDs, parent/child links and
context propagation across HTTP. Implementing full OTLP ingestion (protobuf,
resource/scope nesting, many signal types) would take days that the 30-day
plan does not have.

## Decision

- Services use the **OpenTelemetry Go SDK** for spans and **W3C `traceparent`** propagation.
- A small custom `SpanExporter` (`internal/telemetry`) converts finished spans to the
  IncidentLens **v1 JSON batch** (`schema_version`, `batch_id`, `spans[]`, `logs[]`) and posts
  them to `POST /v1/telemetry/batches`.
- Logs go through a `slog.Handler` that stamps `trace_id`/`span_id` from the request context,
  so logs and traces correlate by ID.
- Client spans carry `peer.service`, which is how the service map learns edges, including the
  demo database (`demo-db`).
- Only `server` spans count as inbound requests in metrics. A server span is an error when its
  HTTP status is 5xx; 4xx (such as 409 out of stock) is the caller's problem, not an outage.

## Consequences

- IncidentLens accepts its own format only. OTLP interoperability is a later feature.
- Telemetry is buffered in memory, bounded (`MaxBuffer`), and retried with the **same
  `batch_id`**, so the API can deduplicate. A crash loses whatever is buffered. `sent`,
  `dropped` and `failed` counters on each service's `/healthz` make that loss visible.
