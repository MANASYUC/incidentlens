# ADR 0004: Accept OTLP, OpenTelemetry's standard wire format

- **Status:** Accepted. Supersedes the transport part of [ADR 0002](0002-telemetry-format.md).
- **Date:** 2026-12-22

## Context

The goal is a product other software can use. Almost every language's
OpenTelemetry SDK, and the OpenTelemetry Collector, can export OTLP. A
custom JSON format means every user would need custom code.

## Decision

- The API process runs an **OTLP/HTTP receiver on port 4318** (the standard port), serving
  `POST /v1/traces` and `POST /v1/logs` in **protobuf or JSON**, optionally **gzip**-compressed.
  `POST /v1/metrics` returns 501: IncidentLens derives its metrics from spans.
- The receiver converts OTLP to the internal model and reuses the durable queue, so OTLP data
  gets the same guarantees as before (202-after-commit, dedupe, back-pressure).
- **Mapping:** `service.name` becomes the service (lower-cased, unsafe characters replaced).
  Span kind SERVER/CONSUMER counts as an inbound request, CLIENT/PRODUCER as an outbound one.
  STATUS_CODE_ERROR or a 5xx on a server span counts as an error. The callee comes from
  `peer.service`, else `db.system`, else `server.address`. Severity maps to debug/info/warn/error.
- **Idempotency:** OTLP has no batch ID, so the batch ID is a hash of the request body (an
  exporter retry resends identical bytes). Logs have no ID, so the event ID is a hash of the record.
- **Errors** follow the OTLP spec: `google.rpc.Status` bodies, 503 + `Retry-After` when the queue
  is full (retryable), 400/413/415 otherwise. Items that cannot be converted are reported via
  `partial_success`.
- **Auth:** the same bearer token as the native endpoint, sent with
  `OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20<token>`.
- **Limits:** 4 MiB per request and 16 MiB after decompression (blocks gzip bombs). Exports with
  more than 2,000 items are split into several queued batches.
- The demo services now use the **official OTLP exporters** (`otlptracehttp`, `otlploghttp`, and
  the `otelslog` bridge), so the demo exercises the same path as any external app. The custom
  span exporter and shipper were removed. The native `POST /v1/telemetry/batches` endpoint stays
  for simple scripts.

## Not yet

- OTLP over gRPC (port 4317). Most SDKs and the Collector can use HTTP instead.
- OTLP metrics.
