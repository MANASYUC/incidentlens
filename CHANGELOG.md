# Changelog

What changed for someone who runs or uses IncidentLens. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
No version has been released yet, so everything is dated instead. Upgrading: [runbook](docs/runbook.md#upgrade-and-roll-back).

## [Unreleased]

### Added

- **The code's own errors.** Exceptions with their stack traces are kept and shown in traces, logs and reports. A report quotes the error that most failed requests had in common.
- **Versions.** `service.version` is recorded. Charts mark the moment a new version starts, and a report says when one began shortly before an incident and how it compares with the version before.
- **Environments.** Telemetry marked as anything but production gets its own service, such as `checkout@staging`, with its own health and incidents. The overview and the map can show one environment.
- **Alerts** to Slack, Discord or any web address when an incident opens, ends or is closed by hand. Signed, retried, and visible in the dashboard. Set `ALERT_WEBHOOK_URL`.
- **An OpenAPI description** of the whole API, in `docs/openapi.json` and at `GET /v1/openapi.json`.
- **`GET /metrics`**: IncidentLens's own health in the Prometheus format.
- A *Bad release* failure in the demo.

### Changed

- Services outside production no longer count towards the production service of the same name. Before, both were mixed.
- A crash inside a request handler is answered with a normal 500 and logged with its stack trace, instead of a cut connection.

### Fixed

- Stored reports from an older version have empty lists instead of `null` for evidence that did not exist yet.

### Security

- The images are built with Go 1.26.12. Earlier 1.26 releases have known holes in the standard library that this code reaches; the automated checks now look for these.

## 2026-12-28

### Added

- A new dashboard: every page first says whether things are all right, one chart per measure, and the time range is part of the address.
- Incidents for services that stop reporting, closing an incident by hand, and limits per service.
- The report of an ended incident is saved, so it is still there when its telemetry has expired.

### Fixed

- Quiet services are judged over several windows, and windows are judged again when telemetry arrives late.
- The report no longer blames a service when an internal span sits between the request and the call that failed.

## 2026-12-27

### Added

- Sign-in with separate tokens for reading, actions and sending telemetry.
- `deploy/`: a release with one public port, optional HTTPS, backups and a smoke test.
- A benchmark, and a much faster way to keep the metrics up to date.

## 2026-12-22

### Added

- Telemetry over OTLP/HTTP from any OpenTelemetry SDK or Collector.
- Incident detection with a timeline, demo failures, reports from evidence, and optional AI investigations that must cite it.

## 2026-12-21

### Added

- The first working version: a demo shop, a durable queue in PostgreSQL, the query API and the dashboard.
