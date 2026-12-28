# Runbook

How to install, check, back up, upgrade and repair the release in [`deploy/`](../deploy).
For developing IncidentLens itself, use the root `compose.yaml` instead (see the [README](../README.md)).

| | Development stack | Release |
| --- | --- | --- |
| Start | `docker compose up --build` | `docker compose -f deploy/compose.yaml up -d --build --wait` |
| Dashboard | http://localhost:5173, no sign-in | http://localhost:8088, sign-in required |
| Secrets | Well-known defaults | Random, in `deploy/.env` |
| Open ports | Six, on 127.0.0.1 | One proxy, on 127.0.0.1 unless you set a domain |
| Demo shop | Always on | Only with `--demo` |
| Data | Its own volume | Its own volume |

Both can run at the same time.

## Install

```sh
deploy/setup.sh --demo     # writes deploy/.env with random secrets; drop --demo for real use only
docker compose -f deploy/compose.yaml up -d --build --wait
deploy/smoke.sh            # checks it from the outside
```

Open http://localhost:8088 and sign in with `DASHBOARD_TOKEN` or `ADMIN_TOKEN` from `deploy/.env`.

### On a server

You need a machine with Docker, a domain name pointing at it, and ports 80 and 443 open.
A server with 2 CPUs and 4 GB of memory matches what the [benchmark](../benchmarks/README.md) used.

```sh
deploy/setup.sh --domain incidents.example.com
docker compose -f deploy/compose.yaml up -d --build --wait
deploy/smoke.sh
```

Caddy gets and renews the HTTPS certificate. **This has been tested locally with HTTPS, not on a public host.**
Leave the demo shop out of a public installation: its controls need the admin token, but it has no purpose there.

## Connect your own apps

The **Connect an app** page fills these in for your server. A service has its own page once it reports: select its name on the overview.

```sh
OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:8088/otlp     # or https://incidents.example.com/otlp
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20<INGEST_TOKEN>"
OTEL_SERVICE_NAME=my-service
OTEL_RESOURCE_ATTRIBUTES=service.version=1.4.2,deployment.environment.name=production
```

From another container on the same machine, use `http://host.docker.internal:8088/otlp`.

## Is it healthy?

- `deploy/smoke.sh` checks health, access control and a trace from end to end.
- The last line of the overview says how much telemetry arrived and whether any is waiting. It becomes a warning when processing falls behind. Also `GET /api/v1/ingestion`.

| Symptom | Meaning | Do |
| --- | --- | --- |
| Oldest pending keeps growing | The worker is down or too slow | `docker compose -f deploy/compose.yaml logs worker`; restart it. Accepted data is safe in the queue |
| Failed jobs above 0 | A batch failed 5 times | `SELECT job_id, last_error FROM telemetry_jobs WHERE state = 'failed'` |
| Apps get 503 with `Retry-After` | 10,000 batches are waiting (`MAX_PENDING_JOBS`) | Fix the worker; exporters retry by themselves |
| Apps get 401 | Wrong `INGEST_TOKEN` | Compare with `deploy/.env` |
| `unsafe production settings` in the API log | A secret is missing, short or reused | Fix `deploy/.env`; the message names it |
| Everyone was signed out | `SESSION_SECRET` or their token changed | Sign in again |

A worker that dies in the middle of a batch loses nothing: its claim runs out after 30 seconds and the batch is processed again.

### Watch IncidentLens itself

`GET /api/metrics` gives IncidentLens's own numbers in the format that Prometheus, Grafana Agent, Datadog and most other monitors read. It needs the dashboard token. For Prometheus:

```yaml
scrape_configs:
  - job_name: incidentlens
    metrics_path: /api/metrics
    authorization: {credentials_file: /etc/prometheus/incidentlens-token}
    static_configs: [{targets: ["localhost:8088"]}]
```

| Number | Worth a warning when |
| --- | --- |
| `up` (made by Prometheus) | 0: the API does not answer |
| `incidentlens_database_up` | 0: the API runs, but its database does not answer |
| `incidentlens_ingest_oldest_pending_seconds` | Above 60 for 5 minutes: the worker is down or too slow, so incidents are found late |
| `incidentlens_ingest_batches{state="failed"}` | It grows: telemetry was given up |
| `incidentlens_alerts_last_24h{state="failed"}` | Above 0: an alert reached nobody |
| `incidentlens_http_requests_total`, `incidentlens_http_request_duration_seconds` | Many answers with a 5xx `code`, or slow ones. Counted since the API started, by `route` |
| `incidentlens_incidents_active` | For a graph beside your own numbers. IncidentLens sends its own [alerts](#alerts) |

Watch it from another machine if you can: a monitor on the same host goes down together with it.

## Data kept

| Data | Kept for |
| --- | --- |
| Traces and logs | `RETENTION`, 24 hours by default |
| 30-second metrics | 14 days, or `RETENTION` if that is longer |
| Finished ingestion jobs | 1 hour. A repeated batch is recognised that long |
| Failed ingestion jobs | `RETENTION` |
| Incidents, timelines, reports with their evidence, alerts sent | Until you delete them |
| Which versions of a service ran when | 14 days, or `RETENTION` if that is longer |

An incident's evidence-only report is saved two minutes after it ends, so it stays readable. Links in it to traces stop working once those expire.

## Detection limits

Set these in `deploy/.env` and run the `up` command again. They apply to the detector and to the reports.

| Setting | Default | Meaning |
| --- | --- | --- |
| `DETECT_ERROR_PERCENT` | 5 | A service failing more than this share of its requests is unhealthy |
| `DETECT_P95_MS` | 500 | A service whose p95 latency is above this is unhealthy |
| `DETECT_P95_MS_BY_SERVICE` | none | Another latency limit for services that are slow by design: `reports=5000,uploads=3000`. It holds in every environment unless one has its own: `reports@staging=9000` |

An incident on a service you retired or renamed never recovers by itself. Close it on its page, signed in as admin.

## Alerts

IncidentLens can post to Slack, Discord or any web address when an incident opens and when it ends. Put the address in `deploy/.env` and run the `up` command again:

```sh
ALERT_WEBHOOK_URL=https://hooks.slack.com/services/...     # several: separate them with commas
```

| For | Get the address from |
| --- | --- |
| Slack | [Create an app](https://api.slack.com/apps), turn on *Incoming Webhooks*, add one to a channel |
| Discord | Channel settings, *Integrations*, *Webhooks*, *New Webhook*, *Copy Webhook URL* |
| Anything else | Your own server. It gets JSON with `type` (`incident.opened`, `incident.resolved`, `incident.closed`), `timestamp` and `data` |

Then open **Incidents** in the dashboard, signed in as admin, and press *Send a test*.

| Setting | Default | Meaning |
| --- | --- | --- |
| `ALERT_WEBHOOK_URL` | none | Where to post. **Treat it as a password**: whoever has it can post there. The dashboard and logs show only its kind and host |
| `ALERT_ENVIRONMENTS` | all | Only these environments: `production` or `production,staging` |
| `ALERT_WEBHOOK_SECRET` | none | Signs messages to your own server the [Standard Webhooks](https://www.standardwebhooks.com) way, so it can tell they are genuine. Make one with `echo "whsec_$(openssl rand -base64 32)"` |
| `DASHBOARD_URL` | `http://localhost:8088`, or your domain | The link in each message |

One message when an incident opens and one when it ends, nothing in between. If an address does not answer, IncidentLens tries again for about half an hour. After
that the incident's page and the overview say what went wrong. A message can arrive twice if the worker is stopped at the wrong moment; `webhook-id` is the same both times.
**IncidentLens cannot tell you that it is down itself.** Have something outside watch `/api/readyz`.

## Back up and restore

```sh
deploy/backup.sh           # writes deploy/backups/incidentlens-<time>.dump
```

Restoring **replaces the current data**:

```sh
cd deploy
docker compose stop api worker
docker compose exec -T postgres pg_restore -U incidentlens -d incidentlens --clean --if-exists < backups/<file>.dump
docker compose up -d --wait
```

Keep a copy of `deploy/.env` somewhere safe too, but not next to the backups.

## Upgrade and roll back

```sh
deploy/backup.sh
git fetch --tags && git checkout v1.1.0          # the version you want
# set VERSION=v1.1.0 in deploy/.env, so the images carry that tag
docker compose -f deploy/compose.yaml up -d --build --wait
deploy/smoke.sh
```

Migrations run by themselves before the new API starts. To go back, set `VERSION` to the old tag and run
`docker compose -f deploy/compose.yaml up -d --no-build --wait`: the old images are still there. If the
newer version changed the database in a way the old one cannot use (its release notes say so), restore the backup too.

## Change a secret

Edit it in `deploy/.env`, then run `up -d` again. Changing a sign-in token ends its sessions. For
`INGEST_TOKEN`, update your apps at the same time. The two database passwords are the exception:
they are set when the database is created, so change them there first (`ALTER ROLE ... PASSWORD`).

## Stop or remove

`docker compose -f deploy/compose.yaml down` stops it and keeps the data. Adding `--volumes` deletes the data.
