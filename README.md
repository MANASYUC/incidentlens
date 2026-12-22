# IncidentLens

An observability and AI-assisted incident investigation platform for distributed applications.
A 30-day capstone: see [docs/project-scope.md](docs/project-scope.md) for the full plan.

**Status:** Phases 1 to 5 of 8 are built, and IncidentLens accepts standard OpenTelemetry (OTLP) data.

| Phase | What works |
| --- | --- |
| 1. Foundations | Go API, PostgreSQL with migrations, React status page, Compose, CI |
| 2. Demo application | Checkout, payment and inventory services with traces, logs, faults and synthetic traffic |
| 3. Data plane | Telemetry ingestion, durable queue, worker pool, 30-second metrics, query API |
| 4. Dashboard | Overview charts, service map, trace waterfall, log explorer |
| OTLP | Any OpenTelemetry SDK or Collector can send traces and logs |
| 5. Incidents | Rule-based detection with deduplication, service health, incident timeline, demo failure scenarios |

Not built yet: AI investigation (6).

## Quick start

Requires Docker with Compose, Go 1.26+ and Node 22+.

```sh
docker compose up --build
```

| URL | What |
| --- | --- |
| http://localhost:5173 | Dashboard: overview, incidents, service map, traces, logs, demo controls |
| http://localhost:4318 | OTLP/HTTP receiver for your own apps (see below) |
| http://localhost:8080/healthz | Liveness: the API process is up |
| http://localhost:8080/readyz | Readiness: the API can reach PostgreSQL (503 if not) |
| http://localhost:8080/v1/services | Requests, errors and p95 latency per service |
| http://localhost:8080/v1/services/graph | Which service calls which |
| http://localhost:8080/v1/traces | Recent traces; add an ID to open one |
| http://localhost:8080/v1/ingestion | Queue depth and failed jobs |
| http://localhost:8080/v1/incidents | Detected incidents; add an ID for the timeline |

The demo traffic starts by itself, so the `/v1` pages fill within a minute.
To see an incident, open **Demo controls** in the dashboard and start a scenario such as
*Payment database slowdown*. Incidents open after about a minute and resolve on their own
once the scenario ends. How detection works: [ADR 0005](docs/decisions/0005-incident-detection.md).
See the [API reference](docs/api.md) for every endpoint and filter.

## AI investigation (optional)

Every incident page has an **Investigation** panel. The *Evidence only* tab
needs nothing: it is computed from the telemetry by fixed rules. The *AI
(Claude)* tab sends the same evidence to Claude and checks every citation in
the answer. It needs an Anthropic API key, which only the worker receives:

```sh
export ANTHROPIC_API_KEY=sk-ant-...   # or put it in .env next to compose.yaml
docker compose up -d                  # recreates api and worker with the key
```

Each run is one request to `claude-opus-5-6` (set `AI_MODEL` to change it),
which uses API credit. Starting a run needs the admin token, which the dev
dashboard adds for you. Without a key the tab says AI is off and everything
else works. `AI_ENABLED=true AI_MODEL=stub` runs the whole pipeline with a
stub that returns the evidence-only report, for tests and keyless demos.
To score the reports against the demo scenarios' known causes, run a few
scenarios one at a time and then `make evaluate`. Design: [ADR 0006](docs/decisions/0006-evidence-reports.md) and
[ADR 0007](docs/decisions/0007-ai-investigation.md).

## Send telemetry from your own app

IncidentLens speaks OTLP/HTTP, the standard OpenTelemetry protocol. Point any OpenTelemetry SDK
or Collector at it with the standard environment variables:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20dev-ingest-token"   # your INGEST_TOKEN
export OTEL_SERVICE_NAME=my-service
```

Traces and logs are accepted (protobuf or JSON, gzip optional). Service-map edges come from
trace context: a call to another instrumented service is drawn to that service automatically.
For uninstrumented dependencies (databases, third-party APIs) set `peer.service`, `db.system`
or `server.address` on the client span. Details: [ADR 0004](docs/decisions/0004-otlp-ingestion.md).

**Through an OpenTelemetry Collector** (gRPC or HTTP from your apps, any language):
[examples/otel-collector](examples/otel-collector) has a Collector config and a Python app.
CI runs it on every change:

```sh
docker compose -f compose.yaml -f examples/otel-collector/compose.yaml up -d --build
pip install opentelemetry-sdk opentelemetry-exporter-otlp-proto-grpc
examples/otel-collector/check.sh   # sends 40 Python traces via the Collector and checks them
```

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
internal/telemetry/   Internal telemetry model and validation
internal/otlp/        OTLP/HTTP receiver and conversion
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
