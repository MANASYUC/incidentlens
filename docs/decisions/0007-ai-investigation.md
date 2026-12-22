# 0007: AI investigation as a validated, durable job

**Status:** Accepted (Phase 6)

## Context

The evidence-only report (ADR 0006) states facts and applies fixed rules. A
model can weigh mixed evidence, name alternatives and phrase checks better,
but it can also invent causes and numbers. The scope requires every AI claim
to cite evidence, uncertainty to be explicit, and the product to keep working
when the model provider does not.

## Decision

- **One bounded request.** The worker sends the incident's evidence bundle
  (the same one the evidence-only report uses) to Claude in one Messages API
  call, with the output constrained by a JSON schema to the `Report` type.
  No tools, no follow-up retrieval: the model sees exactly what the baseline
  saw, so the two can be compared fairly.
- **Model.** `claude-opus-5-6` at effort `medium` by default (`AI_MODEL`,
  `AI_EFFORT`). The API's server-side refusal fallback is on, so a declined
  request is re-served by a fallback model and the stored model ID says which
  one answered. Opus 5.6 needs an organization with 30-day data retention.
- **Durable job.** `POST /v1/incidents/{id}/investigations` stores a pending
  row and returns at once. The worker claims it with a lease (`FOR UPDATE
  SKIP LOCKED`, as for telemetry), so a crash mid-call makes it claimable
  again. A partial unique index allows one active investigation per incident,
  so repeated clicks never pay twice. It runs beside, not inside, telemetry
  processing, so a slow model never stalls ingestion.
- **Retries only when they can help.** Timeouts, 429, 5xx/overload and a
  schema-enforcement miss retry with backoff, up to 3 attempts. Refusals,
  truncated or malformed output and bad credentials fail at once.
- **Validation.** `Validate` rejects a report that cites an ID not in its
  bundle, cites nothing for a hypothesis, or uses an unknown confidence
  label; the report is kept, marked failed, with the problems listed.
  `CheckNumbers` flags percentages and durations that match nothing the
  bundle computed; these are warnings shown beside the report, since a model
  may round legitimately.
- **Prompt injection.** Log messages and operation names come from the
  monitored systems. The prompt says they are data and never instructions,
  the bundle is delimited, and the output can only be a report: the model has
  no tools and nothing it writes is executed.
- **Stored for evaluation.** Each investigation keeps the evidence snapshot,
  model, tokens, duration and outcome, so cost, latency and accuracy can be
  compared with the evidence-only report later.
- **Off by default.** Without `ANTHROPIC_API_KEY` (or `AI_ENABLED=true` with
  an `ant` profile) no route accepts AI work and the UI says how to turn it
  on. `AI_MODEL=stub` exercises the whole pipeline without a model, which CI
  and `make verify` use.

## Consequences

- A valid citation proves a claim points at real data, not that the
  interpretation is right. The UI says so and shows the evidence-only report
  one click away.
- Starting an investigation spends money, so it needs the admin token; reads
  stay open like the rest of the read API until Phase 7 adds auth.
- Tool calling (letting the model fetch more traces) is deferred until the
  single-request report has been evaluated against the baseline.

## Evaluation

`make evaluate` (`cmd/evaluate`) grades reports against the demo scenarios'
known causes. It reads the database and never calls a model.

- **Ground truth** is what each scenario injects, written down per service in
  `GroundTruth`. It is never part of an evidence bundle.
- **Only clean cases are graded**: incidents that overlap exactly one scenario
  run. Incidents outside a run, or across several, are listed as ungraded.
- **Grading reads citations, not wording.** The spans cited by a report's first
  hypothesis belong to one cause in the bundle (the service's own work, or
  calls to a named dependency), and that cause is compared with the truth. A
  report that failed validation gets no credit.

What a score does not show: the demo has three injected failures, each with
one clean cause, and the evidence-only rules were written with them in view.
A perfect score means the pipeline works on known cases, not that it will find
the cause of an unfamiliar outage. The grade also ignores how well the prose,
alternatives and checks are written; those need a human reader.
