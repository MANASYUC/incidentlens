# API reference

Base URL: `http://localhost:8088/api` for the release, `http://localhost:8080` for the development stack. All responses are JSON, except `/metrics`. Every response carries `X-Request-ID`.

**Machine-readable:** [openapi.json](openapi.json) describes every endpoint, parameter and field in the OpenAPI 3.1 format. A running server gives it out at `GET /v1/openapi.json`. Import it into Postman, Insomnia or Swagger UI, or make a client from it. It is made from the server's own list of routes and types, and a test compares it with real answers ([ADR 0014](decisions/0014-api-description-and-metrics.md)).

## Access

| Credential | Can | Sent as |
| --- | --- | --- |
| `INGEST_TOKEN` | Send telemetry, nothing else | `Authorization: Bearer` |
| `DASHBOARD_TOKEN` | Read everything under `/v1`, and `/metrics` | `Authorization: Bearer`, or a session |
| `ADMIN_TOKEN` | Read, start AI investigations, close incidents, control the demo | `Authorization: Bearer`, or a session |

Everything except `/healthz`, `/readyz` and `/v1/session` needs a credential by default.
When `DASHBOARD_TOKEN` is unset (the local development stack) reads are open.
`ADMIN_TOKEN` falls back to `DEMO_ADMIN_TOKEN`. Design: [ADR 0008](decisions/0008-access-control.md).

## Errors

```json
{"error": {"code": "invalid_request", "message": "…", "details": ["…"]}, "request_id": "9f2c…"}
```

| Status | `code` | When |
| --- | --- | --- |
| 400 | `invalid_request`, `invalid_json` | Bad parameters or body |
| 401 | `unauthorized` | Missing or invalid credential |
| 403 | `forbidden`, `cross_origin` | The credential may only read, or a browser request came from another site |
| 404 | `not_found` | Unknown resource |
| 413 | `too_large` | Batch over 4 MiB |
| 422 | `invalid_batch` | Batch failed validation; `details` lists each problem |
| 409 | `not_active`, `no_targets` | The incident has already ended, or no alert address is set |
| 429 | `too_many_attempts`, `ai_daily_limit` | 10 failed sign-ins in a minute from one address, or `AI_DAILY_LIMIT` reached |
| 503 | `overloaded`, `unavailable` | Retry after `Retry-After` seconds |

## Common query parameters

- Time range: `minutes=N` (1–360) **or** `from`/`to` (RFC 3339). Default: last 15 minutes. Max 6 hours.
- Pagination: `limit` (1–200, default 50) and `cursor` (the `next_cursor` from the previous page; treat it as opaque).

## Endpoints

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/healthz` | Process liveness |
| GET | `/readyz` | 503 if PostgreSQL is unreachable |
| GET | `/metrics` | IncidentLens's own health in the Prometheus text format. See [Watch IncidentLens itself](runbook.md#watch-incidentlens-itself) |
| GET | `/v1/openapi.json` | This API in the OpenAPI format |
| GET | `/v1/session` | `{auth_required, role, demo}` for this caller |
| POST | `/v1/session` | `{"token": "…"}`. Sets an HttpOnly session cookie that lasts 12 hours |
| DELETE | `/v1/session` | Signs out this browser |
| POST | `:4318/v1/traces`, `:4318/v1/logs` | **OTLP/HTTP** (protobuf or JSON, gzip). Bearer token. See ADR 0004 |
| POST | `/v1/telemetry/batches` | `Authorization: Bearer $INGEST_TOKEN`. Returns 202 `{batch_id, accepted_items, duplicate}` |
| GET | `/v1/ingestion` | Queue depth, oldest pending age, failed jobs, recent throughput |
| GET | `/v1/services` | Per service: requests, errors, error rate, rps, p95 (from raw spans) |
| GET | `/v1/services/{service}/versions` | Which versions ran and when, the latest first |
| GET | `/v1/services/graph` | Observed `from → to` edges with calls, errors, p95 and a sample trace |
| GET | `/v1/metrics?service=` | 30-second windows: request/error counts, p50/p95, and the detector's `verdict` (`healthy`, `unhealthy`, `insufficient`) with its reason |
| GET | `/v1/traces?service=&status=error&min_duration_ms=` | Trace summaries, newest first |
| GET | `/v1/traces/{traceId}` | All spans, correlated logs, `exceptions` with their stack traces, and `missing_parents` |
| GET | `/v1/logs?service=&level=&trace_id=&q=` | `level` is a minimum; `q` is a substring match |
| GET | `/v1/incidents?status=active\|open\|recovering\|resolved&limit=` | Newest first |
| GET | `/v1/incidents/{id}` | Incident plus `events` (timeline with the window each was judged on), `related` (incidents sharing traces), `sample_traces`, and the `rules` it was judged by. `kind` is `health` or `silence` |
| POST | `/v1/incidents/{id}/close` | End an active incident by hand (admin token). 204, or 409 if it has already ended |
| GET | `/v1/incidents/{id}/report` | Evidence-only investigation: `report` (summary, observed impact, possible causes with confidence and cited evidence IDs, checks, limitations), the `evidence` bundle it was computed from, and `problems` from citation validation. Recomputed on each request until the incident ends, then saved (`saved_at`) |
| GET | `/v1/incidents/{id}/investigations` | AI investigations of an incident, newest first, plus `enabled` and `model` |
| POST | `/v1/incidents/{id}/investigations` | Queue an AI investigation (admin token). 202 with the new job, 200 with the one already queued or running, 503 `ai_disabled` when no key is configured |
| GET | `/v1/investigations/{id}` | One investigation: state, report, citation `problems` (fail it), number `warnings` (don't), model, tokens, duration, and the `evidence` bundle the model was given |
| GET | `/v1/alerts?incident_id=&limit=` | Where alerts go (`targets`: kind and host only) and the newest `alerts` with their state, attempts and error |
| POST | `/v1/alerts/test` | Send a test message to every address. Admin. 202, or 409 `no_targets` |
| GET | `/v1/demo/status` | Scenario catalog and recent runs. 404 on a server without the demo application |
| POST | `/v1/demo/scenarios` | `{"scenario": "payment_db_slowdown", "duration_seconds": 180}` (max 600). Admin. 201 with the run |
| POST | `/v1/demo/reset` | Clears every fault and burst. Admin |

`/v1/services` rows also carry `health` (`healthy`, `degraded`, `low_traffic`, `no_data`, `unknown`), `max_p95_ms` (its latency limit), `health_reason`, `active_incident_id`, `environment`, `version` and `version_since`.

A service outside production is named with its environment, as in `checkout@staging`, in every response and parameter.

## Telemetry batch (v1)

```json
{
  "schema_version": 1,
  "batch_id": "6f1c…",
  "spans": [{
    "trace_id": "32 hex", "span_id": "16 hex", "parent_span_id": "16 hex",
    "service": "checkout", "operation": "POST /checkout", "kind": "server|client|internal",
    "start_time": "RFC 3339", "end_time": "RFC 3339", "status": "ok|error",
    "http_status": 200, "peer_service": "payment", "attributes": {"k": "v"},
    "status_message": "…", "version": "1.4.2", "environment": "staging",
    "exceptions": [{"type": "TimeoutError", "message": "…", "stacktrace": "…", "time": "RFC 3339"}]
  }],
  "logs": [{
    "event_id": "unique", "timestamp": "RFC 3339", "service": "checkout",
    "level": "debug|info|warn|error", "message": "…", "trace_id": "…", "span_id": "…",
    "environment": "staging", "exception": {"type": "…", "message": "…", "stacktrace": "…"}
  }]
}
```

Limits: 2,000 items per batch, 32 attributes and 8 exceptions per item, 2,048-character strings, 8 KiB per stack trace.
Unknown fields and text containing NUL (`\u0000`) are rejected.
