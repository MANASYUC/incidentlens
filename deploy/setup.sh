#!/bin/sh
# Writes deploy/.env with fresh random secrets. Run it once per installation.
#
#   deploy/setup.sh                                # this machine only, http://localhost:8088
#   deploy/setup.sh --demo                         # the same, with the demo shop and its failure controls
#   deploy/setup.sh --domain incidents.example.com # a server: HTTPS on ports 80 and 443
set -eu
cd "$(dirname "$0")"
domain="" demo=""
while [ $# -gt 0 ]; do
  case "$1" in
    --demo) demo=1 ;;
    --domain) shift; domain=${1:?--domain needs a name} ;;
    *) echo "usage: deploy/setup.sh [--demo] [--domain NAME]" >&2; exit 2 ;;
  esac
  shift
done
if [ -e .env ]; then
  echo "deploy/.env already exists, so nothing was changed. Its database password must keep matching the database." >&2
  exit 1
fi
secret() { od -An -N24 -tx1 /dev/urandom | tr -d ' \n'; }

umask 077 # only you can read the file
{
  echo "# Written by deploy/setup.sh. Keep it private and never commit it."
  echo "VERSION=$(git describe --tags --always 2>/dev/null || echo latest)"
  if [ -n "$domain" ]; then
    printf 'SITE_ADDRESS=%s\nBIND_ADDRESS=0.0.0.0\nHTTP_PORT=80\nHTTPS_PORT=443\nDASHBOARD_URL=https://%s\n' "$domain" "$domain"
  else
    printf 'SITE_ADDRESS=http://localhost\nBIND_ADDRESS=127.0.0.1\nHTTP_PORT=8088\nHTTPS_PORT=8443\n'
  fi
  echo
  echo "# Sign in to the dashboard with one of these."
  echo "DASHBOARD_TOKEN=$(secret)"
  echo "ADMIN_TOKEN=$(secret)"
  echo "# Your apps send telemetry with this one."
  echo "INGEST_TOKEN=$(secret)"
  echo
  echo "# Internal. The passwords are fixed once the database exists."
  echo "SESSION_SECRET=$(secret)"
  echo "POSTGRES_PASSWORD=$(secret)"
  echo "APP_DB_PASSWORD=$(secret)"
  echo
  echo "# Optional: turns on AI investigation. https://platform.claude.com/"
  echo "ANTHROPIC_API_KEY="
  echo
  echo "# Optional: tells Slack, Discord or another web address about incidents. See docs/runbook.md#alerts"
  echo "ALERT_WEBHOOK_URL="
  if [ -n "$demo" ]; then
    printf '\n# The demo shop.\nCOMPOSE_PROFILES=demo\nDEMO_CHECKOUT_URL=http://checkout:8083\nDEMO_ADMIN_TOKEN=%s\n' "$(secret)"
  fi
} > .env
echo "Wrote deploy/.env. Next:"
echo "  docker compose -f deploy/compose.yaml up -d --build --wait"
echo "  deploy/smoke.sh"
