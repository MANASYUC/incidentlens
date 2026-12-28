# ADR 0013: Alerts from the incident timeline

**Status:** accepted. Extends [ADR 0005](0005-incident-detection.md).

## Problem

An incident that nobody hears about helps nobody. The first version showed incidents only to whoever was looking at the dashboard.

Sending a message from the detector is the obvious way, and it has two faults. A slow Slack would slow detection down. And a crash between "incident saved"
and "message sent" would lose the message, or the other way round announce an incident that was never saved.

## Decision

**The timeline is the outbox.** The detector already writes an `opened` or `resolved` event in the same transaction as the incident. A separate loop in the
worker turns new events into rows of `alerts`, one per address, and sends them. The detector does not change and never waits.

**Each address has its own queue.** It is the queue pattern used for telemetry and investigations: claim with a lease, retry with growing pauses, give up after
eight attempts over about half an hour. An address that is down does not delay another. The end of an incident waits for its beginning, so messages arrive in order.

**Two messages per incident.** One when it opens, one when it ends. Recovering and failing again within an incident is not news. The message carries the
evidence report's own first lines, so it says where the fault most likely is and not only that there is one.

**The address is a secret and is treated like one.** Whoever has a Slack webhook address can post to that channel. It lives in the worker's environment only. The
database, the API, the dashboard and the logs know a hash, the kind and the host. Errors are stripped of it, and the error page of an unknown server is never stored,
because such pages like to repeat the address. For the same reason it cannot be set in the dashboard.

**Text from telemetry is escaped** for Slack and Discord, so a service cannot name itself `<!channel>` and wake everyone. Redirects are not followed.

**Standard format for everyone else.** Other addresses get JSON with [Standard Webhooks](https://www.standardwebhooks.com) headers, and a signature if a secret is set.
Receivers can check it with an existing library.

## Consequences

- At least once: a worker killed after sending and before saving sends again, with the same `webhook-id`.
- A new address hears about what happens from then on. Events older than an hour are never sent, so an upgrade or a long stop does not cause a flood.
- One fault can open incidents on several services, and each sends its own message. They name the same cause. Joining them into one message is a possible next step.
- There are no schedules, escalation or acknowledgement. For those, send the webhook to a tool that does them.
