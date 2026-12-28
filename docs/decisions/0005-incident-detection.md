# 0005: Rule-based incident detection with deduplication

**Status:** Accepted (Phase 5). Extended by [ADR 0011](0011-quiet-late-and-silent.md): quiet services, late requests and silence.

## Context

IncidentLens needs to say "something is wrong" without paging on every
blip, and without hiding a real problem. The input is the 30-second metric
windows the worker already computes per service (request count, error count,
p95 from raw span durations).

## Decision

A detector loop in the worker judges each **completed** window exactly once
(15 s grace after the window ends, so queued telemetry can land first).

- **Classify** a window: fewer than 10 requests is *insufficient* (no verdict,
  no state change); error rate over 5 % or p95 over 500 ms is *unhealthy*;
  otherwise *healthy*.
- **Open** an incident after 2 consecutive unhealthy windows (about 60 s).
  One noisy window never pages.
- **Deduplicate** by fingerprint `environment:service:health`. A unique
  partial index allows at most one unresolved incident per fingerprint, so a
  lasting problem adds timeline events to one incident.
- **Recover / resolve**: the first healthy window marks it *recovering*; 3
  consecutive healthy windows resolve it. Unhealthy again while recovering
  *reopens* the same incident.
- **No data is not healthy.** If a service sends nothing for 2 minutes its
  health becomes `no_data`, never green.

The rules are a pure function (`incidents.Classify` and `Rules.Step`) with
table tests; the database part only stores what they decide. Each service is
judged in one transaction holding `FOR UPDATE` on its `service_health` row,
so two workers cannot judge the same window.

Related incidents are linked only when they overlap in time **and** share
traces, because shared traces show a dependency while time overlap alone
does not. The UI says this shows connection, not cause.

## Demo scenarios

The scenario controller can run only allowlisted scenarios (four at first) with bounded
parameters and an automatic end; each run is stored in `scenario_runs` as
ground truth for evaluating detection (and, later, AI reports). The demo
endpoints require `DEMO_ADMIN_TOKEN` and do not exist when it is unset.

Measured on the local stack (base load 5 checkouts/s):

| Scenario | Result |
| --- | --- |
| payment_db_slowdown (1.1 s) | payment and checkout incidents opened 36 s after start; resolved 96 s after the fault ended; linked by 630 shared traces |
| payment_outage (80 % 503) | payment (86 % errors) and checkout (74 %) incidents; inventory stayed healthy |
| inventory_slowdown (600 ms) | inventory incident (p95 602 ms); payment unaffected |
| traffic_burst (40 rps) | no incident: the stack absorbed the load, which is the honest result |

## Consequences

- Fixed thresholds suit the demo, not every service. Per-service rules and
  baselines (e.g. "3× the usual p95") are a later improvement.
- Detection delay is 2 windows + grace, about 75–90 s. Faster detection
  would mean more false alarms.
- Only inbound (server) spans count, so a service that only makes outbound
  calls is never judged.
