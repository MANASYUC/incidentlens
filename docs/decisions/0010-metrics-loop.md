# ADR 0010: Recompute metrics once a second, not once a batch

**Status:** accepted, Phase 7

## Problem

Each stored batch recomputed every 30-second window it touched from all of the window's raw spans,
under a lock per window. That is correct, and at the demo's load it is invisible. The benchmark showed what it
costs: at 4,000 records/s the workers ended 34 to 53 seconds behind. `pg_stat_statements` on a
30-second run gave the reason:

| Statement | Calls | Total time |
| --- | ---: | ---: |
| Wait for the per-window lock | 1,000 | 38.2 s |
| Recompute the windows | 1,000 | 22.0 s |
| Insert spans | 1,000 | 3.0 s |

The work grows with the square of the load: twice the traffic means twice the batches, and each one
reads a window that is twice as big. More workers would only have made the queue for the lock longer.

## Decision

A batch now only *marks* its windows, by adding rows to `stale_windows` in the transaction that stores its
spans. One loop takes all marks about once a second and recomputes each window once.

Why no count can be lost:

- A mark commits together with its spans, so a mark never exists without its data or the other way round.
- The loop deletes the marks first and reads the spans in a **second statement**. Under PostgreSQL's
  default isolation that statement sees everything committed so far, which includes the spans behind every mark it took.
- A batch that commits later adds its own new mark. There is no unique key on the table, so it is
  never merged into a mark that is just being deleted.
- If the loop crashes, its transaction rolls back and the marks are still there.
- An advisory lock lets one process recompute at a time, so an older result cannot overwrite a newer one.

`TestRecomputeDuringAnOpenWriteDoesNotLoseCounts` and `TestRepeatedRestartsLoseNothing` cover this.

## Trade-offs

- Metrics run about a second behind the traces. Incident detection waits 15 seconds after a window ends anyway.
- Each pass still reads whole windows. The next limit is a window too big to recompute in about a
  second. A slow pass delays the next one instead of piling up, so charts would lag while ingestion continues.

## Alternatives

- **Add to counters** instead of recomputing: cheap, but a retried batch would be counted twice unless every
  insert reports exactly which rows were new, and p95 cannot be updated by adding.
- **More workers or a bigger database:** pays more for the same wasted work.
