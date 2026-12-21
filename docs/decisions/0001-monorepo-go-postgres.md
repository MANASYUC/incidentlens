# ADR 0001: One Go monorepo with PostgreSQL and Compose

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

IncidentLens has two systems (a demo application and the observability platform),
a frontend, and a 30-day, single-developer budget. The scope's goals are to learn Go,
SQL and concurrency, and to ship a reproducible demo.

## Decision

- One repository holds all Go services, the frontend, migrations and docs.
- Go services use the standard library `net/http` router (Go 1.22+ method patterns), `log/slog` and `pgx`.
- PostgreSQL is the only datastore for now; it will also back the job queue in Phase 3.
- Schema changes are plain SQL migrations applied by `golang-migrate` as a one-shot Compose job.
- Docker Compose is the single way to run the whole stack locally and in CI.

## Alternatives considered

- **Separate repos per service:** cleaner ownership, but more overhead than one person needs, and cross-service changes become multi-repo PRs.
- **A web framework (Gin, Echo, chi):** less boilerplate, but hides the HTTP fundamentals the project is meant to teach. Revisit if routing gets painful.
- **Migrations run by the API at startup:** fewer moving parts, but couples schema changes to app restarts and races when several replicas start.
- **An ORM:** faster CRUD, but the project wants hands-on SQL, indexes and transactions.

## Consequences

- Shared Go code lives in `internal/` and cannot be imported by other modules.
- Every new table is a numbered migration with a matching down file.
- CI can bring up the real stack and smoke-test it, not just run unit tests.
