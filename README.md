# IncidentLens

An observability and AI-assisted incident investigation platform for distributed applications.
A 30-day capstone: see [docs/project-scope.md](docs/project-scope.md) for the full plan.

**Status:** Phases 1 to 3 of 8 are built.

| Phase | What works |
| --- | --- |
| 1. Foundations | Go API, PostgreSQL with migrations, React status page, Compose, CI |
| 2. Demo application | Checkout, payment and inventory services with traces, logs, faults and synthetic traffic |
| 3. Data plane | Telemetry ingestion, durable queue, worker pool, 30-second metrics, query API |

Not built yet: the dashboard (4), incident detection (5) and AI investigation (6).

## Quick start

Requires Docker with Compose, Go 1.26+ and Node 22+.

```sh
docker compose up --build
```

| URL | What |
| --- | --- |
| http://localhost:5173 | React dashboard shell (shows API and database status) |
| http://localhost:8080/healthz | Liveness: the API process is up |
| http://localhost:8080/readyz | Readiness: the API can reach PostgreSQL (503 if not) |
| http://localhost:8080/v1/services | Requests, errors and p95 latency per service |
| http://localhost:8080/v1/services/graph | Which service calls which |
| http://localhost:8080/v1/traces | Recent traces; add an ID to open one |
| http://localhost:8080/v1/ingestion | Queue depth and failed jobs |

The demo traffic starts by itself, so the `/v1` pages fill within a minute.
See the [API reference](docs/api.md) for every endpoint and filter.

Useful commands (see the [Makefile](Makefile)):

```sh
make test       # Go tests with the race detector (database tests need TEST_DATABASE_URL)
make lint       # gofmt + go vet
make psql       # SQL shell on the IncidentLens database
make clean-env  # stop everything and delete the database volume
```

Run the API without Docker: `cp .env.example .env`, start Postgres, then `go run ./cmd/api`.

## Layout

```text
cmd/api/              API entry point (config, DB pool, graceful shutdown)
cmd/worker/           Processes queued telemetry
cmd/traffic-generator Sends synthetic checkouts to the demo application
demo/                 Checkout, payment and inventory services
internal/config/      Environment-based configuration
internal/httpapi/     HTTP handlers and middleware
internal/healthclient Typed HTTP client for the API
internal/telemetry/   Batch format, validation and the shipper services use
internal/queue/       Durable job queue on PostgreSQL
internal/worker/      Worker pool and housekeeping
internal/storage/     Telemetry writes and queries
internal/demo/        Shared demo service code and fault injection
migrations/           SQL migrations (golang-migrate format)
web/                  React + TypeScript + Vite frontend
docs/                 Architecture, decisions and learning log
```

The layout follows section 14 of the scope and grows as phases add packages.

## Phase 1 exercises (yours to do)

These come from the scope's verification column and are left for you on purpose:

1. **Day 1:** Explain logs, metrics and traces using one checkout request. Write it in `docs/learning/day-01.md`.
2. **Day 2:** Change the `/healthz` handler yourself (for example, add an `uptime_seconds` field) and add a test for it.
3. **Day 3:** Run `make clean-env && make up`, then `make psql` and query `app_info`. Write the next migration yourself (for example, add a row or a column) and roll it back.

## Documentation

- [Architecture](docs/architecture.md)
- [Decision records](docs/decisions/)
- [Learning log](docs/learning/)
