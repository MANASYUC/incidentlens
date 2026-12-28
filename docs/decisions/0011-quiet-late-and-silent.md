# ADR 0011: Detect quiet, late and silent failures

**Status:** accepted, after the first release. Extends [ADR 0005](0005-incident-detection.md).

## Problem

A review of the first release found four ways to be down without an incident. The demo showed none of them, because it has steady
traffic, short timeouts and no custom spans.

| Failure | What the first detector did |
| --- | --- |
| A service with under 10 requests per window fails every one | Never judged it, and called it healthy |
| A dependency hangs, so requests fail only after a minute | Judged the window 15 seconds after it ended, from the quick requests alone, and never looked again |
| A service with steady traffic dies | Showed *No data* and opened nothing |
| A service is retired during an incident | Kept that incident open for ever |

It was also noisy where traffic is thin: at 10 requests per window, one failure is already 10%.

## Decision

**Judge quiet services over a longer time.** A window with fewer than 10 requests is pooled with the quiet windows just before it,
up to 5 minutes, until there are 10. It counts as unhealthy only if something in the window itself went wrong, so one old failure is
not counted twice. If 5 minutes are not enough, the service is *low traffic*, not *healthy*.

**Require three bad requests.** One or two failed or slow requests never make a window unhealthy, whatever the percentage.

**Judge a window again when it changes.** Each window stores its verdict and which version of the window it was reached on. When late spans
change the window, the detector judges it again and replays what follows. Windows that already belong to an incident only raise its peaks, so no
event is repeated. A service whose requests have just finished late gets 60 more seconds of patience for ten minutes. Without that, every window of a
hang would look healthy first and bad a minute later, and the incident would flap.

**Open an incident for silence.** When a service with steady traffic stops, the detector waits for at least 2 minutes *and* until 20 requests are
missing at its usual rate. A busy service is reported in 2 minutes, one with 4 requests a minute after 5. It stays quiet when silence proves nothing:

- after a restart or a laptop waking up, until it has listened for the whole time itself;
- while accepted telemetry is still waiting in the queue;
- for services without steady traffic, such as a smoke test or a script.

If the service already has an incident, silence becomes an event in that one. The report asks the only witnesses left, the services that call it: if their
calls fail it is probably down, and if they succeed only its telemetry stopped.

**Let a person close an incident.** An admin can close one by hand. If the service is still failing, its next bad windows open a new one.

**Allow other limits.** `DETECT_ERROR_PERCENT`, `DETECT_P95_MS` and, for services that are slow by design,
`DETECT_P95_MS_BY_SERVICE=reports=5000,uploads=3000`.

## Consequences

- `internal/incidents/coverage_test.go` plays each of these failures against a real database, 15 seconds at a time.
- A failure of one or two requests out of ten no longer opens an incident. That is the price of being quiet.
- If the IncidentLens API itself is unreachable for minutes while its worker runs, every steady service looks silent.
- Limits are still fixed numbers. Nothing learns what is normal for a service.
