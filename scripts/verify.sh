#!/bin/sh
# Full-stack verification loop: builds a fresh, separate copy of the stack,
# then proves the product works end to end.
#
#   make verify          # run every check, then remove the test stack
#   KEEP=1 make verify   # leave the test stack running afterwards
#
# It uses its own Compose project ("incidentlens-verify") with its own
# database volume, so your normal stack's data is never touched. It needs
# the same ports, so stop your normal stack first (`docker compose stop`).
set -eu
cd "$(dirname "$0")/.."

PROJECT=incidentlens-verify
compose() { docker compose -p "$PROJECT" -f compose.yaml -f examples/otel-collector/compose.yaml "$@"; }
step() { printf '\n==> %s\n' "$*"; }
fail() { printf '\nFAILED: %s\n' "$*" >&2; exit 1; }

for port in 5173 8080 4318; do
  if curl -s -o /dev/null "http://localhost:$port" 2>/dev/null; then
    fail "port $port is in use. Stop your running stack first: docker compose stop"
  fi
done

step "1/4 Starting a fresh test stack (separate database)"
# Remove any test stack left over from an earlier run (project $PROJECT only).
compose down --volumes --remove-orphans >/dev/null 2>&1 || true
# AI_MODEL=stub runs the AI investigation path without a key or a model call.
AI_ENABLED=true AI_MODEL=stub DETECT_INTERVAL=5s compose up -d --build --wait || fail "the stack did not start; see: docker compose -p $PROJECT logs"
for _ in $(seq 1 120); do
  curl -fsS localhost:5173/api/readyz >/dev/null 2>&1 && break
  sleep 2
done
curl -fsS localhost:5173/api/readyz >/dev/null || fail "the dashboard or API did not become ready"
echo "API and dashboard are up."

step "2/4 Python app through an OpenTelemetry Collector"
[ -d .venv ] || python3 -m venv .venv
.venv/bin/pip install -q "opentelemetry-sdk>=1.46" "opentelemetry-exporter-otlp-proto-grpc>=1.46"
PATH="$PWD/.venv/bin:$PATH" examples/otel-collector/check.sh || fail "collector check"

step "3/4 Browser end-to-end test (about 4 minutes: incidents use real 30-second windows)"
(cd web && npm ci --silent && npx playwright install chromium >/dev/null && npx playwright test) ||
  fail "browser test; open the report with: cd web && npx playwright show-report"

step "4/4 Cleaning up"
if [ "${KEEP:-}" = 1 ]; then
  echo "Test stack left running (project $PROJECT). Remove it with:"
  echo "  docker compose -p $PROJECT down --volumes"
else
  compose down --volumes >/dev/null 2>&1
  echo "Test stack removed."
fi
printf '\nAll checks passed.\n'
