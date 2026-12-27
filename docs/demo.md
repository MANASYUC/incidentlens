# Demo walkthrough

A five-minute tour that shows a failure from start to finish. Use the release with the demo shop
(see [Try it](../README.md#try-it)), signed in with `ADMIN_TOKEN`, running for at least two minutes.

| Time | Show | Say |
| --- | --- | --- |
| 0:00 | **Overview** | A shop with three services sends standard OpenTelemetry data. These charts come from its real requests, in 30-second windows. |
| 0:30 | **Traces**, open one | One checkout calls inventory, then payment. The bars show where the time went. |
| 1:00 | **Demo controls**, start *Payment service outage* for 3 min | Payment now answers 503 to most requests. Only I know that; the detector and the reports are never told. |
| 1:15 | **Service map** | The line from checkout to payment turns red. Clicking it opens a failing request. |
| 2:15 | **Incidents**, open the payment one | It took two bad windows in a row, so one bad moment does not page anyone. Checkout has its own incident, linked as related. |
| 2:45 | The **Investigation** panel | It places the fault inside payment, not in the database it calls. Every claim links to a record. Click one. |
| 3:30 | *What this report cannot see* | It says what it does not know. With a key, the AI tab does the same job, and a made-up citation is rejected. |
| 4:00 | **Demo controls**, *Reset all faults* | Recovery takes three healthy windows, so the incident does not flap. |
| 4:15 | [Benchmark results](../benchmarks/README.md) | At 4,000 records/s workers fell behind. Profiling showed the metrics were recalculated for every batch. Once a second is enough. |

## The failures

| Scenario | What it does | What you should see |
| --- | --- | --- |
| Payment service outage | Payment answers 503 to 80% of requests | Payment and checkout incidents for errors. Payment's report says the errors start inside payment |
| Payment database slowdown | The query inside payment takes longer | Latency incidents. Payment's report points at the database call |
| Inventory slowdown | Inventory waits before answering | Checkout's report points at its calls to inventory |
| Traffic burst | More checkouts per second | Higher rates and **no** incident, as long as the shop copes |

An incident usually opens one to two minutes after a failure starts: two bad 30-second windows, plus 15 seconds for late data. Every scenario ends by itself, and *Reset* ends it now.
