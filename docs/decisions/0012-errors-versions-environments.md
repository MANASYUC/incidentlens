# ADR 0012: Keep errors, versions and environments

**Status:** accepted. Extends [ADR 0004](0004-otlp-ingestion.md) and [ADR 0006](0006-evidence-reports.md).

## Problem

OpenTelemetry apps already say three things that IncidentLens threw away, and they are the first three things anyone asks in an outage:

| Question | Sent as | What happened to it |
| --- | --- | --- |
| What exactly failed? | Exceptions with type, message and stack trace | Dropped. A report could say *where* requests failed, not *what* the code said |
| Did we just release something? | `service.version` | Dropped |
| Is this real users or a test system? | `deployment.environment.name` | Dropped, and staging traffic was mixed into production's error rate |

## Decision

**Store each error once, beside what carried it.** OpenTelemetry is moving exceptions from span events to log records, and most
SDKs still send span events, so both are read. An error is stored under the evidence ID of the span or log that carried it, so a report can cite it.
Reports group errors by service, type and message (with numbers and IDs masked) and count the requests each was seen in.
A long stack trace keeps its two ends, because the cause is at one of them in every language.

**Treat an environment as part of the service's name.** `checkout` in staging is stored as `checkout@staging`: another service with its own health, metrics,
limits and incidents. Production, and telemetry that names no environment, keeps the plain name, so nothing changes for existing apps. Every query, index and
detection rule works as before. The other way, an environment column on every table and in every query, costs much more and one forgotten filter would mix
the two again. A service that is called takes its caller's environment when it sends no telemetry of its own.

**Record when a version runs, not only which.** `service_versions` holds one row per stretch of time, so going back to an old version is a new row and not a
silent return. During a rolling release two versions run side by side, which is normal.

**Say what the timing shows, and no more.** If a new version of an involved service began in the 30 minutes before the first bad window, the report says so and
compares the failing requests of both versions. It never raises its confidence because of timing alone, and suggests going back as the test that would prove it.

## Consequences

- Stack traces can hold internal names and, rarely, values from a request. They follow the same access rules and the same 24-hour retention as logs. The
  AI report sends a shortened trace to Anthropic with the rest of the evidence.
- An app that sets no `service.version` still works. The report lists the missing version under *What this report cannot see*.
- Service names cannot contain `@` themselves.
- The demo has a *Bad release* failure: payment starts to report version 1.1.0 and fails 40% of its requests with a real error from its code.
