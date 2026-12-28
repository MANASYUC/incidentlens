#!/bin/sh
# Checks a running release from the outside, the way a browser and an
# instrumented app reach it. Safe on a live system: it adds one small trace
# from a service called "smoke-test".
#
#   deploy/smoke.sh              # health, access control, telemetry in and out (seconds)
#   deploy/smoke.sh --incident   # also break the demo shop, read the report and see the alert go out (about 3 minutes)
set -eu
cd "$(dirname "$0")"
[ -f .env ] || { echo "deploy/.env is missing; run deploy/setup.sh" >&2; exit 1; }
set -a; . ./.env; set +a

case "$SITE_ADDRESS" in
  http://localhost) URL=http://localhost:$HTTP_PORT ;;
  *) URL=https://$SITE_ADDRESS ;;
esac
URL=${BASE_URL:-$URL}
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT

# Tokens go through a config file, so they never show in the process list.
bearer() { printf 'header = "Authorization: Bearer %s"\n' "$1" > "$tmp/auth"; }
code() { curl -s -o "$tmp/body" -w '%{http_code}' "$@" || true; }
check() { # name wanted actual
  if [ "$3" = "$2" ]; then echo "ok    $1"; else echo "FAIL  $1: got $3, want $2"; cat "$tmp/body"; echo; exit 1; fi
}

echo "Checking $URL"
check "database reachable"                200 "$(code "$URL/api/readyz")"
check "dashboard loads"                   200 "$(code "$URL/")"
grep -q '<div id="root">' "$tmp/body" || { echo "FAIL  the page is not the dashboard"; exit 1; }
check "reading needs a token"             401 "$(code "$URL/api/v1/services")"
check "sending telemetry needs a token"   401 "$(code -X POST -H 'Content-Type: application/json' -d '{}' "$URL/otlp/v1/traces")"
bearer "$INGEST_TOKEN"
check "the ingest token cannot read"      401 "$(code -K "$tmp/auth" "$URL/api/v1/services")"

hex() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }
trace=$(hex 16); now=$(date +%s)
body='{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"smoke-test"}}]},"scopeSpans":[{"spans":[{"traceId":"'$trace'","spanId":"'$(hex 8)'","name":"GET /smoke","kind":2,"startTimeUnixNano":"'$now'000000000","endTimeUnixNano":"'$now'005000000"}]}]}]}'
check "telemetry is accepted"             200 "$(code -K "$tmp/auth" -X POST -H 'Content-Type: application/json' -d "$body" "$URL/otlp/v1/traces")"
bearer "$DASHBOARD_TOKEN"
i=0; until [ "$(code -K "$tmp/auth" "$URL/api/v1/traces/$trace")" = 200 ] || [ $i -ge 20 ]; do i=$((i+1)); sleep 0.5; done
check "the trace can be read back"        200 "$(code -K "$tmp/auth" "$URL/api/v1/traces/$trace")"
check "the API describes itself"          200 "$(code -K "$tmp/auth" "$URL/api/v1/openapi.json")"
check "its own metrics can be read"       200 "$(code -K "$tmp/auth" "$URL/api/metrics")"
grep -q '^incidentlens_database_up 1$' "$tmp/body" || { echo "FAIL  the metrics do not say that the database is up"; cat "$tmp/body"; exit 1; }
check "a viewer cannot start actions"     403 "$(code -K "$tmp/auth" -X POST "$URL/api/v1/incidents/1/investigations")"
if [ -z "${DEMO_CHECKOUT_URL:-}" ]; then
  check "demo controls do not exist"      404 "$(code -K "$tmp/auth" "$URL/api/v1/demo/status")"
fi

if [ "${1:-}" = --incident ]; then
  [ -n "${DEMO_CHECKOUT_URL:-}" ] || { echo "--incident needs the demo shop (deploy/setup.sh --demo)" >&2; exit 1; }
  echo "Breaking the payment service for 2 minutes..."
  sleep "${WARMUP:-60}" # a little normal traffic first, for the baseline
  bearer "$ADMIN_TOKEN"
  check "the admin starts a scenario"     201 "$(code -K "$tmp/auth" -X POST -d '{"scenario":"payment_outage","duration_seconds":120}' "$URL/api/v1/demo/scenarios")"
  id=""; i=0
  while [ -z "$id" ] && [ $i -lt 60 ]; do
    i=$((i+1)); sleep 3
    code -K "$tmp/auth" "$URL/api/v1/incidents?status=active" >/dev/null
    id=$(tr '{' '\n' < "$tmp/body" | grep '"service":"payment"' | sed -n 's/.*"incident_id":\([0-9]*\).*/\1/p' | head -1)
  done
  [ -n "$id" ] || { echo "FAIL  no payment incident opened within 3 minutes"; exit 1; }
  echo "ok    incident #$id opened"
  check "its report can be read"          200 "$(code -K "$tmp/auth" "$URL/api/v1/incidents/$id/report")"
  grep -q 'inside payment itself' "$tmp/body" || { echo "FAIL  the report does not place the fault in payment"; cat "$tmp/body"; exit 1; }
  echo "ok    the report places the fault inside payment"
  if [ -n "${ALERT_WEBHOOK_URL:-}" ]; then
    sent='"kind":"opened","incident_id":'$id',"state":"sent"'; i=0
    until code -K "$tmp/auth" "$URL/api/v1/alerts?incident_id=$id" >/dev/null && grep -q "$sent" "$tmp/body"; do
      i=$((i+1)); [ $i -lt 20 ] || { echo "FAIL  the alert was not delivered"; cat "$tmp/body"; exit 1; }
      sleep 1
    done
    echo "ok    the alert about it was delivered"
  fi
  check "the demo is reset"               200 "$(code -K "$tmp/auth" -X POST "$URL/api/v1/demo/reset")"
fi
echo "All checks passed."
