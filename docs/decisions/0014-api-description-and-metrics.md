# ADR 0014: One list of routes, described in OpenAPI, and metrics without a library

Status: accepted, 2026-12-28

## Context

Other software should be able to use IncidentLens without reading its source, and whoever runs it should be able to watch it with the monitor they already have. Two formats are standard for that: OpenAPI for the API, and the Prometheus text format for the server's own health.

## Decision

**The routes are data.** `internal/httpapi/routes.go` lists every operation once: its path, who may call it, its parameters and the Go types it takes and returns. The server registers its handlers from that list, and `OpenAPI()` describes the same list. The JSON schemas come from the Go types by reflection. So a route or a field cannot exist without being described.

- An operation's access is part of the list, and leaving it out means "needs a sign-in". `requireRead` still denies everything that `public()` does not name, so a mistake in the list cannot open a route.
- `docs/openapi.json` is a copy for people and tools that read the repository. A test fails when it is out of date (`make openapi`).
- Tests send a request to every read for a service with a real incident and compare the answers with the description. They also try every operation without a token and with the viewer's, and compare that with the access it claims.

**The metrics are written by hand.** Counters, one histogram and a few gauges come to about 200 lines. The official library would bring a dozen packages for features that are not used here.

- Requests are labelled with the route that matched, never with the path, and unknown methods and paths share one label. Otherwise anybody could make the server remember as many series as they like.
- Numbers from the database are read when they are asked for. If the database is down, `/metrics` still answers, with `incidentlens_database_up 0`.
- `/metrics` needs the dashboard token like every other read, because it is served on the public port.

**A panic answers 500.** The same middleware that counts requests catches a panic, logs its stack trace with the request ID, and answers like any other error. If part of the answer was already sent it cuts the connection, so that nobody takes half an answer for a whole one.

## Alternatives

- *Write the OpenAPI file by hand, or generate the server from it.* By hand it goes stale without anyone noticing. Generating the server means a generator and its templates in the build, for 28 operations.
- *Comments that a tool turns into OpenAPI (swag).* The comments repeat what the types already say and can be wrong.
- *Send IncidentLens's own telemetry to itself.* Nice to show, but it goes silent exactly when it is needed.

## Consequences

- A new endpoint is one entry in a list, and its description comes with it.
- Two types with the same name cannot both be in the API; the test says so.
- The description has no text for single fields. The guide in `docs/api.md` explains the ones that need it.
