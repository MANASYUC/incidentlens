# Architecture

This document describes what actually runs today and where it is heading.
Keep it aligned with the code; the target design lives in [project-scope.md](project-scope.md) section 4.

## Foundations (Phase 1)

```mermaid
flowchart LR
    B[Browser] -->|/api/*| V[Vite dev server :5173]
    V -->|proxy| A[Go API :8080]
    A -->|pgx pool| PG[(PostgreSQL :5432)]
    M[migrate job] -->|runs once at startup| PG
```

| Component | Responsibility |
| --- | --- |
| `cmd/api` | Loads config, opens a pgx connection pool, serves HTTP, shuts down gracefully on SIGTERM |
| `internal/httpapi` | `/healthz` (process alive) and `/readyz` (database reachable), plus request-logging middleware |
| `internal/healthclient` | Typed client with timeouts; the pattern demo services will use to call each other |
| `migrations/` | Versioned SQL applied by `golang-migrate` before the API starts |
| `web/` | React shell that calls `/api/readyz` and shows loading, success and error states honestly |

### Liveness vs readiness

`/healthz` never touches dependencies, so it answers "is the process running?".
`/readyz` pings PostgreSQL with a 2 second deadline and returns 503 when it cannot,
answering "should this instance get traffic?". Orchestrators restart on failed liveness
but only stop routing on failed readiness, which is why the two are separate.

### Startup order

Compose starts `postgres`, waits for its healthcheck, runs `migrate` to completion,
then starts `api`, then `web`. A failed migration stops the API from starting with
a schema it does not expect.

## Demo application (Phase 2)

```mermaid
flowchart LR
    TG[traffic-generator :8084] -->|POST /checkout| C[checkout :8083]
    C -->|GET /stock/id, 800ms| I[inventory]
    C -->|POST /authorize, 1500ms| P[payment]
    I --> DB[(demo-db)]
    P --> DB
    C & I & P -.->|v1 JSON batches| A[IncidentLens API]
```

- **Deadlines:** checkout has a 2.5s total budget, 800ms for inventory and 1500ms for payment.
  A timed-out dependency becomes a 504, any other failure a 502, out of stock a 409.
- **Faults:** each service has `GET/POST/DELETE /admin/fault` (Bearer `ADMIN_TOKEN`) with
  `delay_ms`, `db_delay_ms` (applied with `pg_sleep` inside the real query) and `error_rate`.
  Values are capped (5s, rate 0..1) and every fault expires (default 5 min, max 15).
- **Traffic:** `traffic-generator` sends seeded, repeatable checkouts at `BASE_RPS` (max 50),
  with `POST /burst {rps, ttl_seconds}` for a bounded burst and back-pressure at 200 in flight.
- **Telemetry:** the services use the standard OpenTelemetry OTLP exporters and send to the
  API's OTLP receiver on port 4318. See [ADR 0004](decisions/0004-otlp-ingestion.md).

## Data plane (Phase 3)

```mermaid
flowchart LR
    S[demo services] -->|POST batch| A[API]
    A -->|INSERT job, then 202| J[(telemetry_jobs)]
    W[worker pool] -->|claim: SKIP LOCKED + lease| J
    W -->|one tx: spans, logs, windows, done| D[(spans / logs / metric_windows)]
    A -->|queries| D
```

- Queue design and guarantees: [ADR 0003](decisions/0003-postgres-queue.md).
- The worker runs `WORKER_CONCURRENCY` goroutines and a maintenance loop that fails exhausted
  jobs, prunes done jobs after 1 hour and raw telemetry after `RETENTION` (24h).
- Endpoints: [api.md](api.md).

## Incident detection (Phase 5)

```mermaid
flowchart LR
    MW[(metric_windows)] -->|completed windows| D[detector loop in worker]
    D -->|one tx per service| H[(service_health)]
    D --> I[(incidents + incident_events)]
    UI[dashboard / API] --> I
    UI -->|POST /v1/demo/scenarios| C[scenario controller]
    C -->|bounded fault, auto-expires| DEMO[demo services]
    C --> R[(scenario_runs: ground truth)]
```

- Rules, deduplication and lifecycle: [ADR 0005](decisions/0005-incident-detection.md).
- The detector runs every `DETECT_INTERVAL` (15 s) next to the ingestion workers.
