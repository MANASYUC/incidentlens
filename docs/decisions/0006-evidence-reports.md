# 0006: Evidence bundles and a deterministic report before any AI

**Status:** Accepted (Phase 6)

## Context

The project's AI investigation must cite evidence and admit uncertainty. To
judge whether a model adds anything, there has to be a baseline that uses the
same evidence with no model at all. Both need one definition of "the
evidence", with stable IDs a reader can open.

## Decision

`internal/investigate` builds one **evidence bundle** per incident, bounded
so it stays readable and cheap to send to a model:

- **Metric windows**: up to 10 healthy windows before the incident as a
  baseline (unhealthy run-up windows are excluded), and every window the
  incident covers. IDs `metric:<service>@<window start>`.
- **Causes**: every failing or slow inbound request of the service in the
  window (up to 2,000) is classified by where it went wrong. A failed request
  is blamed on the direct call it made that also failed; a slow request on
  its slowest call if that call took at least half its time; otherwise on the
  service's own work. Up to 3 example spans per cause, citing the blamed call
  (`span:<trace>:<span>`).
- **Logs**: up to 5 distinct warning/error messages with counts and one
  example each (`log:<event id>`).
- **Dependencies, callers and related incidents** (`incident:<id>`), with the
  relation (dependency, caller, or only shared traces).
- **Gaps**: what the bundle cannot show, such as uninstrumented dependencies,
  a thin baseline, a small sample, or an incident still in progress.

The **deterministic report** turns the bundle into a summary, observed
impact, up to 4 possible causes, checks and limitations. Confidence is a
fixed rule: *high* when one cause explains at least 80 % of at least 20
requests, *medium* at 50 %, else *low*; high drops to medium when the blamed
dependency is uninstrumented, the baseline is under 3 windows, or the sample
was truncated.

`Validate` checks any report, deterministic or AI, against its bundle:
required fields, known confidence labels, every cause cites evidence, every
cited ID is in the bundle.

## Consequences

- The report is recomputed on each request (a few indexed queries), so it
  improves as late telemetry arrives. AI reports will be stored with a
  snapshot of the bundle they were given, since a model call is slow and paid.
- Blame follows direct calls only. A failure two hops down is attributed to
  the first hop, which then has its own incident and report; the report
  points there ("open incident #N first").
- A valid citation shows where a claim came from; it does not prove the
  explanation. The UI says so.
