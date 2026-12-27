# Benchmarks

What one IncidentLens can take on one machine, how it was measured, and the two limits that measuring found.

A **record** is one span or one log line. In this test one checkout request makes 7.

## Results (2026-12-27)

| | Offered records/s | Stored records/s | Accept p95 | Stored after, p95 | Backlog at the end | Trace list p95 | Rejected or failed |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Before | 100 | 102 | 6.5 ms | 477 ms | 0.3 s | 27 ms | 0 |
| Before | 1,000 | 997 | 5.3 ms | 471 ms | 0.3 s | 213 ms | 0 |
| Before | 2,000 | 1,996 | 6.1 ms | 432 ms | 0.2 s | 452 ms | 0 |
| Before | 4,000 | 2,632 | 11.4 ms | 33.0 s | 33.8 s | 1.1 s | 0 |
| **After** | 100 | 102 | 5.1 ms | 474 ms | 0.3 s | 5 ms | 0 |
| **After** | 1,000 | 999 | 4.8 ms | 480 ms | 0.2 s | 17 ms | 0 |
| **After** | 2,000 | 1,993 | 4.7 ms | 481 ms | 0.3 s | 20 ms | 0 |
| **After** | 4,000 | 3,983 | 6.3 ms | 479 ms | 0.3 s | 40 ms | 0 |
| **After** | 8,000 | 7,963 | 12.1 ms | 474 ms | 0.3 s | 113 ms | 0 |
| **After** | 12,000 | 11,924 | 16.9 ms | 537 ms | 0.4 s | 208 ms | 0 |

- **Accept** is how long an app waits for its export to be answered.
- **Stored after** is the time from being accepted to being queryable. About half a second is normal when idle: workers look for new work every 500 ms.
- **Backlog at the end** is how long the workers needed to finish after the load stopped. More than a second or two means they could not keep up.
- **Trace list** is the dashboard's list of recent requests, asked for once a second during the load.

All 2,289,000 accepted records in these runs were stored, and requests sent twice on purpose (1 in 50) were not stored twice.
The load tool fails if the counts differ.

**Worker killed.** At 1,000 records/s the worker was stopped with `kill -9` after 25 seconds and started again 10 seconds later.
The longest wait for a record was 10 seconds, up to 144 batches waited, and all 65,100 accepted records were stored.
No batch happened to be in progress at that moment. One that is waits until its 30-second claim runs out, which `TestCrashBeforeCompleteIsRecovered` and
`TestRepeatedRestartsLoseNothing` cover.

## What was slow, and what changed

**1. Metrics were recomputed for every batch.** At 4,000 records/s the old version stored only 2,632 a second and
ended 34 seconds behind. (An earlier run of the same test ended 53 seconds behind.) In the database, about 80% of the statement time went to recomputing metric windows and waiting for the lock around that.
Recomputing changed windows once a second instead removed the limit. [ADR 0010](../docs/decisions/0010-metrics-loop.md) explains why this is still correct.

**2. The trace list read every trace in the time range to show the newest 50.** Its p95 grew with the data, to 1.1 s.
It now walks back through time in slices and stops when the page is full. `TestTracesMatchesGroupingEverything` compares it, page by page, with the original query.

Both changes are in all "After" rows, so the table does not show how much each did alone.

**Next limit: the service map.** At 8,000 and 12,000 records/s its query took 1.4 s and 2.4 s at p95, because it matches every call in the range
with the request it caused. Storing map edges once a second, the way metrics are, would be the next step. At 1,000 records/s it takes 134 ms.

## Method

- **Machine:** 4 virtual CPUs (Intel Xeon 2.30 GHz), 15 GB memory, Linux 6.18, a cloud sandbox. The load tool, API, worker and database share it.
- **Database:** PostgreSQL 17 in Docker with default settings, limited to 2 CPUs and 2 GB. Empty at the start of every run.
- **Service:** API and worker as ordinary processes, 4 worker goroutines, detector every 15 seconds.
- **Load:** OTLP over HTTP with protobuf, about 100 spans or 40 logs per request. Requests start on a fixed schedule whether or not earlier ones
  finished, so a slow server shows up as waiting instead of as less load. 5 seconds of warm-up, 60 seconds measured, then wait until the queue is empty.
- **Meanwhile:** the overview, map, metrics and trace list are requested every second, as by a few open dashboards.

Run it yourself (Go and Docker needed; it uses its own temporary database):

```sh
make bench
RATES="500 2000" DURATION=30s benchmarks/run.sh
KILL_WORKER=1 RATES=1000 benchmarks/run.sh
```

Raw results are in [`results/`](results).

## What this does not show

- One run per rate, on a shared virtual machine. Differences of a few percent mean nothing; the ones above are far larger.
- One minute per run. The database stays small enough to fit in memory, which a full day of data at these rates would not.
- Three services and uniform traffic. Many services, or very large traces, would behave differently.
- How far metrics run behind at the highest rates was not measured. They are recomputed about once a second, more slowly when windows are big.
- The highest rate here is where the test stopped, not a proven limit.
