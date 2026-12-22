#!/bin/sh
# Sends the Python app's telemetry through the Collector and checks that
# IncidentLens stored it with errors, cross-service traces, logs linked to
# traces, and the right service-map edge. Used by CI; runnable locally
# after `docker compose -f compose.yaml -f examples/otel-collector/compose.yaml up -d`.
set -eu
API=${API:-http://localhost:8080}
python3 "$(dirname "$0")/python_app.py" --endpoint "${OTLP_GRPC:-localhost:14317}" --requests 40

for i in $(seq 1 30); do
  n=$(curl -fsS "$API/v1/traces?service=py-shop&status=error&limit=50" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["traces"]))')
  [ "$n" -ge 10 ] && break
  sleep 2
done
echo "error traces: $n"
[ "$n" -eq 10 ]

curl -fsS "$API/v1/traces?service=py-shop&status=error&limit=1" | python3 -c '
import json, sys
t = json.load(sys.stdin)["traces"][0]
assert sorted(t["services"]) == ["py-shop", "py-stock"], t
print("trace spans services:", t["services"])'

curl -fsS "$API/v1/logs?service=py-stock&level=error&limit=50" | python3 -c '
import json, sys
logs = json.load(sys.stdin)["logs"]
assert len(logs) == 10 and all(l["trace_id"] for l in logs), logs
print("error logs linked to traces:", len(logs))'

curl -fsS "$API/v1/services/graph" | python3 -c '
import json, sys
edges = [(e["from"], e["to"], e["calls"], e["errors"]) for e in json.load(sys.stdin)["edges"]]
assert ("py-shop", "py-stock", 40, 10) in edges, edges
print("edge:", edges)'
echo "collector check passed"
