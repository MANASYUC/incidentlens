#!/bin/sh
# Benchmark IncidentLens on this machine.
#
#   benchmarks/run.sh                       # the standard set of rates, about 6 minutes
#   RATES="500 2000" DURATION=30s benchmarks/run.sh
#   KILL_WORKER=1 RATES=500 benchmarks/run.sh   # kill -9 the worker mid-run, restart it 10 s later
#
# It starts its own PostgreSQL container with fixed limits, and runs the API
# and worker built from this checkout as ordinary processes. Every run starts
# from an empty database. Nothing else on the machine is touched. Needs Go and Docker.
set -eu
cd "$(dirname "$0")/.."

RATES=${RATES:-"100 1000 2000 4000"}
DURATION=${DURATION:-60s}
LABEL=${LABEL:-$(git describe --always --dirty)}
OUT=${OUT:-benchmarks/results/$(date +%Y-%m-%d)-$LABEL.jsonl}
DB=incidentlens-bench-db
WORK=$(mktemp -d)
export INGEST_TOKEN=bench-ingest DASHBOARD_TOKEN=bench-view DETECT_INTERVAL=15s
export DATABASE_URL="postgres://bench:bench@127.0.0.1:55499/bench?sslmode=disable"
export HTTP_ADDR=127.0.0.1:18090 OTLP_ADDR=127.0.0.1:14390

pids=""
stop_all() {
  for p in $pids; do kill "$p" 2>/dev/null || true; done
  pids=""
  docker rm -f "$DB" >/dev/null 2>&1 || true
}
trap 'stop_all; rm -rf "$WORK"' EXIT INT TERM

go build -o "$WORK" ./cmd/api ./cmd/worker ./cmd/loadtest

echo "| Run | Offered records/s | Stored records/s | Accept p95 ms | Persist p95 ms | Max queue (jobs) | Drain s | Rejected / failed | Trace list p95 ms |"
echo "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |"
for rate in $RATES; do
  stop_all
  docker run -d --name "$DB" --cpus 2 --memory 2g -p 127.0.0.1:55499:5432 \
    -e POSTGRES_USER=bench -e POSTGRES_PASSWORD=bench -e POSTGRES_DB=bench postgres:17-alpine >/dev/null
  # Over TCP: the image's first start answers on its socket before it is ready.
  until docker exec "$DB" pg_isready -q -h 127.0.0.1 -U bench 2>/dev/null; do sleep 0.3; done
  cat migrations/*.up.sql | docker exec -i "$DB" psql -q -v ON_ERROR_STOP=1 -U bench bench
  "$WORK/api" >"$WORK/api.log" 2>&1 & pids="$pids $!"
  "$WORK/worker" >"$WORK/worker.log" 2>&1 & worker=$!; pids="$pids $worker"
  until curl -fsS "http://$HTTP_ADDR/readyz" >/dev/null 2>&1; do sleep 0.2; done
  if [ "${KILL_WORKER:-}" = 1 ]; then
    (sleep 25; kill -9 "$worker") &
    (sleep 35; exec "$WORK/worker" >"$WORK/worker2.log" 2>&1) & pids="$pids $!"
  fi
  "$WORK/loadtest" -api "http://$HTTP_ADDR" -otlp "http://$OTLP_ADDR" -rate "$rate" -duration "$DURATION" -label "$LABEL" -out "$OUT"
done
echo "Raw results: $OUT"
