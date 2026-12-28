# IncidentLens

[![CI](https://github.com/MANASYUC/incidentlens/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/MANASYUC/incidentlens/actions/workflows/ci.yml)
[![CodeQL](https://github.com/MANASYUC/incidentlens/actions/workflows/codeql.yml/badge.svg?branch=main)](https://github.com/MANASYUC/incidentlens/actions/workflows/codeql.yml)

See what your services are doing, notice when one breaks, and get a report that shows its evidence.

IncidentLens collects traces and logs from any app that speaks OpenTelemetry. It works out request rates, errors and
latency, opens an incident when a service stays unhealthy, and explains where the fault most likely is, with a link to every
trace and log behind each claim. Claude can write the investigation too, and any answer that cites evidence it was not given is rejected.

![An incident with its evidence report](docs/images/incident.png)

**What it does**

- **Takes standard telemetry.** OTLP over HTTP from any OpenTelemetry SDK or Collector. No special agent.
- **Fits in with other tools.** The API is described in the [OpenAPI format](docs/openapi.json), and `/metrics` gives IncidentLens's own health in the Prometheus format.
- **Does not lose accepted data.** Batches go through a durable queue in PostgreSQL. Workers can be killed mid-batch and retries never double-count.
- **Stays quiet.** It takes two bad 30-second windows and at least three failed or slow requests to open an incident, and three good windows to close it. A lasting problem stays one incident.
- **Quotes the code.** Exceptions keep their type, message and stack trace, and reports group them by cause.
- **Notices releases.** When a new version starts just before the trouble, the report says so and compares it with the old one. Staging is watched apart from production.
- **Tells you.** Slack, Discord or any web address hears when an incident opens and when it ends, with the likely cause and a link. [Set it up](docs/runbook.md#alerts).
- **Shows its work.** Reports say how confident they are, what they could not see, and link to the records they used.

Measured on a 4-core machine: it stored 8,000 spans and logs a second without falling behind, and 95% could be queried within half a second. [How it was measured](benchmarks/README.md).

## Try it

You need Docker with Compose. This starts IncidentLens with a small demo shop you can break on purpose:

```sh
git clone https://github.com/MANASYUC/incidentlens.git && cd incidentlens
deploy/setup.sh --demo
docker compose -f deploy/compose.yaml up -d --build --wait
grep ^ADMIN_TOKEN= deploy/.env
```

Open http://localhost:8088 and sign in with that token. Then:

1. Give the **Overview** a minute, until it says all services are healthy.
2. Open **Demo controls** and start *Payment service outage*.
3. In about a minute and a half the Overview names the broken service and the likely cause. Open the incident to see the evidence, and click a cited trace.
4. Press *Stop all failures* and watch the incident recover.

The [demo walkthrough](docs/demo.md) takes this further. To run it for real, on a server, or to back it up, see the [runbook](docs/runbook.md).

![The overview while payment is failing](docs/images/overview.png)

Each small bar is 30 seconds of one service, as the detector judged it. Healthy time makes a low, even line and an outage stands up out of it.

## Connect your own app

The **Connect an app** page shows these settings filled in for your server, with the commands that add OpenTelemetry to a Node.js or Python
app without changing its code, and says when the first data arrives. In short: set the standard OpenTelemetry variables, using the `INGEST_TOKEN` from `deploy/.env`:

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:8088/otlp
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20<INGEST_TOKEN>"
export OTEL_SERVICE_NAME=my-service
export OTEL_RESOURCE_ATTRIBUTES=service.version=1.0.0,deployment.environment.name=production
```

Send traces and logs. Metrics are worked out from the traces, so IncidentLens does not take them. Calls between instrumented services appear on the
map by themselves; for a database or third-party API set `peer.service`, `db.system` or `server.address` on the client span
([details](docs/decisions/0004-otlp-ingestion.md)). For gRPC, or many apps, put an OpenTelemetry Collector in between:
[a working example with a Python app](examples/otel-collector).

## AI investigation (optional)

Every incident has an *Evidence only* report, made by fixed rules. To add the *AI (Claude)* one, put an
[Anthropic API key](https://platform.claude.com/) in `deploy/.env` as `ANTHROPIC_API_KEY` and run the `up` command again.
Each run is one request to `claude-opus-5-6` (`AI_MODEL` changes it) and costs API credit. Only the admin can start one, at most 50 a day
(`AI_DAILY_LIMIT`). The incident's evidence, which includes log messages and operation names, is sent to Anthropic; nothing is sent otherwise.

## Limits, honestly

- One host and one PostgreSQL. No high availability.
- Two shared sign-in tokens, not user accounts.
- Telemetry is kept for 24 hours by default. It is a tool for incidents, not an archive.
- Detection looks at error rate and p95 latency of incoming requests, and at services that stop reporting. The limits are [settings](docs/runbook.md#detection-limits). It does not learn what is normal for your service.
- It cannot tell you that it is down itself. Have something outside watch `/api/readyz` or [its metrics](docs/runbook.md#watch-incidentlens-itself).
- The evidence-only report was scored on this demo's own failures, 6 of 6 correct. That shows the pipeline works on known cases, not that it will find the cause of any outage. The AI report has not been scored yet.

## Develop

Needs Go 1.26+, Node 22+ and Docker.

```sh
docker compose up --build    # live-reloading dashboard on http://localhost:5173, no sign-in, demo shop included
make check                   # formatting, tests, web build (about 1 min; TEST_DATABASE_URL adds the database tests)
make verify                  # a fresh stack, a Python app through a Collector, browser tests (about 8 min)
make bench                   # the benchmark (about 6 min)
make evaluate                # score the reports against the demo failures' known causes
```

| Where | What |
| --- | --- |
| `cmd/` | `api`, `worker`, `traffic-generator`, `loadtest`, `evaluate` |
| `internal/otlp`, `telemetry`, `queue`, `worker`, `storage` | The path from an OTLP request to stored data |
| `internal/incidents`, `investigate`, `alerts` | Detection; evidence, reports and Claude; messages to Slack and others |
| `internal/httpapi`, `config` | API, access control, settings |
| `demo/`, `internal/demo`, `internal/scenarios` | The demo shop and its failures |
| `web/` | Dashboard: React, TypeScript, Vite |
| `deploy/`, `benchmarks/`, `examples/` | Release files, load test, Collector example |

**Read next:** [architecture](docs/architecture.md), [API](docs/api.md), [design decisions](docs/decisions/),
[runbook](docs/runbook.md), [changelog](CHANGELOG.md), [how to contribute](CONTRIBUTING.md), [security](SECURITY.md), [benchmarks](benchmarks/README.md), [demo walkthrough](docs/demo.md).

Built as a 30-day capstone with Claude Code. The original plan is in [docs/project-scope.md](docs/project-scope.md).
