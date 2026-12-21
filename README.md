# IncidentLens

An observability and AI-assisted incident investigation platform for distributed applications.
A 30-day capstone: see [docs/project-scope.md](docs/project-scope.md) for the full plan.

**Status:** Phase 1 (foundations). A Go API, PostgreSQL with migrations and a React shell run together locally.

## Quick start

Requires Docker with Compose, Go 1.25+ and Node 22+.

```sh
docker compose up --build
```

| URL | What |
| --- | --- |
| http://localhost:5173 | React dashboard shell (shows API and database status) |
| http://localhost:8080/healthz | Liveness: the API process is up |
| http://localhost:8080/readyz | Readiness: the API can reach PostgreSQL (503 if not) |

Useful commands (see the [Makefile](Makefile)):

```sh
make test       # Go tests with the race detector
make lint       # gofmt + go vet
make psql       # SQL shell on the IncidentLens database
make clean-env  # stop everything and delete the database volume
```

Run the API without Docker: `cp .env.example .env`, start Postgres, then `go run ./cmd/api`.

## Layout

```text
cmd/api/              API entry point (config, DB pool, graceful shutdown)
internal/config/      Environment-based configuration
internal/httpapi/     HTTP handlers and middleware
internal/healthclient Typed HTTP client for the API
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
