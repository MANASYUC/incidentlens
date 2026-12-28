# Architecture

What runs, and why it is shaped this way. The reasons in full are in the [decision records](decisions/).

## The whole system

```mermaid
flowchart LR
    APPS[Your apps, or the demo shop] -->|OTLP over HTTP| API
    B[Browser] --> P[Caddy: dashboard + proxy]
    P -->|/api| API
    P -->|/otlp| API
    subgraph IncidentLens
      API[api] -->|1. store the batch, then answer 200| Q[(telemetry_jobs)]
      Q -->|2. claim with a lease| W[worker pool]
      W -->|3. spans, logs, stale marks, done: one transaction| D[(spans, logs)]
      D -->|4. once a second| M[(metric_windows)]
      M -->|5. judge finished windows| I[(incidents)]
      I -->|6. on request| R[evidence report / Claude]
      I -->|7. opened or ended| N[alerts]
    end
    N --> S[Slack, Discord, any web address]
    API -->|reads| D & M & I
```

Follow one failed checkout through it:

1. The shop's OpenTelemetry SDK exports the request's spans and logs. The API validates them, stores the batch as one
   queue row, and only then answers. From here a crash cannot lose it.
2. A worker claims the row for 30 seconds. If the worker dies, the claim runs out and another takes over.
3. Spans, logs, the marks for metrics and "done" are committed together, so a batch is stored completely or not at all.
4. A loop recomputes the 30-second windows that changed: requests, errors, p50 and p95 per service.
5. 15 seconds after a window ends the detector judges it, and again if late requests change it. Two unhealthy windows in a row open an incident, three healthy ones resolve it.
6. The incident page collects the evidence (windows, failing traces, log messages, related incidents) and says where the fault
   most likely is, with a link to each record. Optionally Claude writes a report from the same evidence, and every citation is checked.

| Process | Does | If it stops |
| --- | --- | --- |
| `api` | Accepts telemetry, answers queries, checks access | Apps retry; the dashboard says the API is unreachable |
| `worker` | Stores batches, computes metrics, detects incidents, sends alerts, runs investigations, deletes old data | Batches wait in the queue; nothing is lost |
| `postgres` | All state, including the queue | Everything waits. Accepted data is on disk |
| `web` (Caddy) | Dashboard, HTTPS, the only open port | No access from outside |

The sections below go through the parts in the order they were built.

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
    C & I & P -.->|OTLP| A[IncidentLens API]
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
    W -->|one tx: spans, logs, stale marks, done| D[(spans / logs / metric_windows)]
    A -->|queries| D
```

- Queue design and guarantees: [ADR 0003](decisions/0003-postgres-queue.md).
- The worker runs `WORKER_CONCURRENCY` goroutines, a loop that recomputes changed metric windows
  ([ADR 0010](decisions/0010-metrics-loop.md)), and housekeeping that fails exhausted jobs, deletes done jobs
  after 1 hour, raw telemetry after `RETENTION` (24h) and metric windows after 14 days.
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

- Rules, deduplication and lifecycle: [ADR 0005](decisions/0005-incident-detection.md). Quiet services, requests that finish late and services that
  go silent: [ADR 0011](decisions/0011-quiet-late-and-silent.md).
- The detector runs every `DETECT_INTERVAL` (15 s) next to the ingestion workers.
- The same service in another environment is a service of its own, `checkout@staging`, so staging never counts against production: [ADR 0012](decisions/0012-errors-versions-environments.md).

## Investigation (Phase 6)

`internal/investigate` builds one evidence bundle per incident. Fixed rules turn it into the *evidence only* report
([ADR 0006](decisions/0006-evidence-reports.md)). The *AI* report sends the same bundle to Claude as a durable job, then
rejects any answer that cites a record the bundle does not contain ([ADR 0007](decisions/0007-ai-investigation.md)).

The bundle includes the errors the code reported and any version that began to run in the 30 minutes before the trouble
([ADR 0012](decisions/0012-errors-versions-environments.md)).

Two minutes after an incident ends, the worker saves its evidence-only report, because the telemetry behind it expires.

## Alerts

`internal/alerts` reads the incident timeline as an outbox: the event and the need to announce it are one committed row. Each address has its own queue with leases,
retries and a stable message ID ([ADR 0013](decisions/0013-alerts.md)).

## The API and its own metrics

`internal/httpapi/routes.go` lists every operation once: path, access, parameters and types.
The server registers its routes from that list and `openapi.go` describes the same list, so
`docs/openapi.json` cannot differ from what runs. `observe.go` gives each request an ID, counts it
for `GET /metrics`, and turns a panic into a logged 500 ([ADR 0014](decisions/0014-api-description-and-metrics.md)).

## Access and release (Phase 7)

- Separate credentials for sending, reading and acting, denied by default: [ADR 0008](decisions/0008-access-control.md).
- The packaged release: [ADR 0009](decisions/0009-deployment.md) and the [runbook](runbook.md).
- Measured limits: [benchmarks](../benchmarks/README.md).
