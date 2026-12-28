# Demo walkthrough

A five-minute tour that shows a failure from start to finish. Use the release with the demo shop
(see [Try it](../README.md#try-it)), signed in with `ADMIN_TOKEN`, running for at least two minutes.

| Time | Show | Say |
| --- | --- | --- |
| 0:00 | **Overview** | A shop with three services sends standard OpenTelemetry data. Each small bar is 30 seconds of one service, judged from its real requests. All healthy. |
| 0:30 | **Traces**, open one | One checkout calls inventory, then payment. The waterfall shows where the time went. |
| 1:00 | **Demo controls**, start *Payment service outage* for 3 min | Payment now answers 503 to most requests. Only I know that; the detector and the reports are never told. |
| 1:15 | **Service map** | The line from checkout to payment turns red and counts the failed calls. Clicking it opens a failing request. |
| 2:15 | **Overview** again | It names the two services in trouble and says where each one's errors come from: checkout's from payment, payment's from inside itself. |
| 2:30 | Open the payment incident | It took two bad windows in a row, so one bad moment is not an incident. The bars stand up where the detector judged it unhealthy. |
| 2:45 | The **Investigation** panel | It places the fault inside payment, not in the database it calls. Every claim links to a record. Click one. |
| 3:30 | *What this report cannot see* | It says what it does not know. With a key, the AI tab does the same job, and a made-up citation is rejected. |
| 4:00 | **Demo controls**, *Stop all failures* | Recovery takes three healthy windows, so the incident does not flap. |
| 4:15 | [Benchmark results](../benchmarks/README.md) | At 4,000 records/s workers fell behind. Profiling showed the metrics were recalculated for every batch. Once a second is enough. |

## The failures

| Scenario | What it does | What you should see |
| --- | --- | --- |
| Payment service outage | Payment answers 503 to 80% of requests | Payment and checkout incidents for errors. Payment's report says the errors start inside payment |
| Payment database slowdown | The query inside payment takes longer | Latency incidents. Payment's report points at the database call |
| Inventory slowdown | Inventory waits before answering | Checkout's report points at its calls to inventory |
| Bad release | Payment starts to report version 1.1.0 and fails 40% of its requests in its own code | Payment's report quotes the error, says a new version began just before, and compares it with 1.0.0. The trace shows the stack trace |
| Traffic burst | More checkouts per second | Higher rates and **no** incident, as long as the shop copes |

An incident usually opens one to two minutes after a failure starts: two bad 30-second windows, plus 15 seconds for late data. Every scenario ends by itself, and *Stop all failures* ends it now.
