#!/bin/sh
# Saves the database to deploy/backups/. Restore steps: docs/runbook.md
set -eu
cd "$(dirname "$0")"
umask 077
mkdir -p backups
file="backups/incidentlens-$(date +%Y%m%d-%H%M%S).dump"
docker compose exec -T postgres pg_dump -U incidentlens -d incidentlens -Fc > "$file.partial"
mv "$file.partial" "$file" # a failed dump never looks like a good one
echo "Saved deploy/$file ($(du -h "$file" | cut -f1))"
