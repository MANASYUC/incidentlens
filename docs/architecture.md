# Architecture

This document describes what actually runs today and where it is heading.
Keep it aligned with the code; the target design lives in [project-scope.md](project-scope.md) section 4.

## Today (Phase 1)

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

## Next (Phase 2)

Checkout, payment and inventory demo services, a separate demo database and
OpenTelemetry trace propagation. See the scope, section 6.1.
