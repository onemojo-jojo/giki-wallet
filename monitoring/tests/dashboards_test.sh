#!/bin/bash
# Starts the real Grafana and Prometheus services and checks access, provisioning and
# every dashboard query. Needs Docker; uses no real data.
set -euo pipefail
export MSYS_NO_PATHCONV=1

cd "$(dirname "$0")/.."
SRC=$(pwd -W 2>/dev/null || pwd)
mkdir -p tests/.tmp
TMP=$(mktemp -d "$SRC/tests/.tmp/run.XXXXXX")
PROJECT="giki-dashboards-test-$$"
export APP_NETWORK="$PROJECT-app" DB_NAME=test SECRETS_DIR="$TMP"
compose() { docker compose -p "$PROJECT" --project-directory "$SRC" -f docker-compose.yml -f "$TMP/override.yml" "$@"; }
cleanup() {
  compose down -v --timeout 2 >/dev/null 2>&1 || true
  docker network rm "$APP_NETWORK" >/dev/null 2>&1 || true
  rm -rf "$TMP"
  rmdir tests/.tmp 2>/dev/null || true
}
trap cleanup EXIT

printf mock-password >"$TMP/grafana_password"
chmod 755 "$TMP" && chmod 644 "$TMP"/*
cat >"$TMP/override.yml" <<YAML
services:
  prometheus: { ports: !reset [] }
  grafana: { ports: !reset [] }
  client:
    image: python:3.13-alpine
    command: python /m/tests/dashboards_check.py
    networks: [monitoring]
    volumes: ["$SRC:/m:ro", "$SRC/../backend/internal:/backend:ro"]
YAML
docker network create "$APP_NETWORK" >/dev/null
compose up -d --quiet-pull prometheus grafana >/dev/null 2>&1 || { echo "FAIL: stack did not start" >&2; exit 1; }
compose run --rm --quiet-pull client || { compose logs --tail 30 grafana >&2; exit 1; }
