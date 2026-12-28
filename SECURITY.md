# Security

## Report a problem

Please do not open a public issue. Use **[Report a vulnerability](https://github.com/MANASYUC/incidentlens/security/advisories/new)** on the Security tab, which only the maintainer can see. Say what you did, what happened, and which version (`GET /healthz` shows it).

This is a one-person project, so an answer can take some time. You will be named in the changelog if you want to be.

## Supported versions

Only the newest commit on `main` gets fixes.

## What it protects, and how

| | |
| --- | --- |
| Reading telemetry | Needs the dashboard or the admin token. Every path is closed unless it is on a short public list |
| Actions (AI, demo, closing incidents, test alerts) | Need the admin token |
| Sending telemetry | Needs the ingest token, which can do nothing else |
| The browser | Sessions are signed, `HttpOnly` and `SameSite=Strict`. A Content Security Policy allows only the dashboard's own files. Requests from other sites are refused |
| Secrets | Live in `deploy/.env` only. Production does not start when one is missing, short or used twice. Alert addresses are never shown or logged |
| The network | Only the proxy is reachable from outside; the API, the worker and PostgreSQL are not |

Details: [access control](docs/decisions/0008-access-control.md), [deployment](docs/decisions/0009-deployment.md), [alerts](docs/decisions/0013-alerts.md).

## What it does not do

- **Telemetry is stored as it arrives.** If your apps put passwords or personal data in span attributes, logs or error messages, IncidentLens stores them, and everyone who can sign in sees them. Remove them in the app or in an OpenTelemetry Collector.
- **An AI investigation sends an incident's evidence to Anthropic**, including log messages, error messages and stack traces. It is off until you set an API key, and only the admin can start one.
- **Alerts carry a short summary** of the incident to the address you set: the names of services, operations and versions, and how many requests failed. Log text and error messages are not in them.
- The sign-in tokens are shared, so there is no record of which person did something.
- The development stack (`compose.yaml` in the main folder) has known passwords and open reads. Never put it on a network that you do not trust.
