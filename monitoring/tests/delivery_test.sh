#!/bin/bash
# Runs the real Compose file, rules and routing against a mock Discord and heartbeat
# monitor. Only timings are shortened. Needs Docker; uses no real webhook or network.
set -euo pipefail
export MSYS_NO_PATHCONV=1

cd "$(dirname "$0")/.."
SRC=$(pwd -W 2>/dev/null || pwd)
mkdir -p tests/.tmp
TMP=$(mktemp -d "$SRC/tests/.tmp/run.XXXXXX")
PROJECT="giki-monitoring-test-$$"
export APP_NETWORK="$PROJECT-app" DB_NAME=test SECRETS_DIR="$TMP"
TOKEN=mock-secret-token

compose() { docker compose -p "$PROJECT" --project-directory "$SRC" -f docker-compose.yml -f "$TMP/override.yml" "$@"; }
cleanup() {
  compose down -v --timeout 2 >/dev/null 2>&1 || true
  docker rm -f "$PROJECT-app" >/dev/null 2>&1 || true
  docker network rm "$APP_NETWORK" >/dev/null 2>&1 || true
  rm -rf "$TMP"
  rmdir tests/.tmp 2>/dev/null || true
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; compose logs --tail 30 alertmanager prometheus >&2; exit 1; }
pass() { echo "ok: $*"; }
mock() { compose exec -T mock wget -qO- "http://127.0.0.1:9000$1"; }
# Evaluate a Python expression against the mock's state, `s`.
check() { mock /state | python3 -c "import json,sys; s=json.load(sys.stdin); sys.exit(not ($1))"; }
wait_for() { # seconds, expression, description
  local end=$((SECONDS + $1))
  until check "$2"; do [ "$SECONDS" -lt "$end" ] || fail "$3"; sleep 1; done
  pass "$3"
}
send_alert() { # name, severity, extra amtool arguments
  local name=$1 severity=$2; shift 2
  compose exec -T alertmanager amtool alert add "$name" severity="$severity" component=test user_email=private@example.test \
    --annotation="summary=\"Test $name\"" --annotation='description="Problem details"' --annotation='runbook_url="https://example.test/runbook"' \
    --alertmanager.url=http://127.0.0.1:9093 "$@"
}
text() { echo "''.join(d['body']['embeds'][0]['description'] for d in s['discord'] if '[$1] $2' in d['body']['embeds'][0]['title'])"; }
got() { echo "any('[$1] $2' in d['body']['embeds'][0]['title'] and d['status'] == ${3:-204} for d in s['discord'])"; }
ALIVE="s['heartbeats'] and s['now'] - s['heartbeats'][-1] < 4"
SILENT="s['heartbeats'] and s['now'] - s['heartbeats'][-1] > 8"

printf 'http://mock:9000/api/webhooks/1/%s' "$TOKEN" >"$TMP/discord_webhook_url"
printf 'http://mock:9000/heartbeat/%s' "$TOKEN" >"$TMP/heartbeat_url"
printf unused >"$TMP/postgres_password"
chmod 755 "$TMP" && chmod 644 "$TMP"/*
sed -E 's/(group_wait|group_interval|repeat_interval): .*/\1: 2s/' alertmanager.yml >"$TMP/alertmanager.yml"
sed -E 's/(scrape_interval|evaluation_interval): .*/\1: 1s/' prometheus.yml >"$TMP/prometheus.yml"
cat >"$TMP/override.yml" <<YAML
services:
  prometheus:
    ports: !reset []
    command: ["--config.file=/etc/prometheus/prometheus.yml", "--storage.tsdb.path=/prometheus", "--rules.alert.resend-delay=1s"]
    volumes: ["$TMP/prometheus.yml:/etc/prometheus/prometheus.yml:ro"]
  alertmanager:
    ports: !reset []
    volumes: ["$TMP/alertmanager.yml:/etc/alertmanager/alertmanager.yml:ro"]
  mock:
    image: python:3.13-alpine
    command: python /mock_receiver.py
    networks: [monitoring]
    volumes: ["$SRC/tests/mock_receiver.py:/mock_receiver.py:ro"]
YAML

docker network create "$APP_NETWORK" >/dev/null
# Stands in for the application, to show that monitoring does not affect it.
docker run -d --name "$PROJECT-app" --network "$APP_NETWORK" python:3.13-alpine python -m http.server 8080 >/dev/null
compose up -d --quiet-pull prometheus alertmanager mock >/dev/null 2>&1 || fail "stack did not start"

for _ in $(seq 30); do mock /state >/dev/null 2>&1 && break; sleep 1; done
wait_for 40 "$ALIVE" "heartbeat reaches the external monitor"

send_alert TestCritical critical
wait_for 20 "$(got CRITICAL TestCritical)" "firing alert reaches Discord"
check "'Problem details' in $(text CRITICAL TestCritical)" || fail "a firing message has no details"
send_alert TestCritical critical --end="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
wait_for 20 "$(got RESOLVED TestCritical)" "recovery reaches Discord"
check "'This alert has ended' in $(text RESOLVED TestCritical) and 'Problem details' not in $(text RESOLVED TestCritical)" ||
  fail "a recovery message reads like a new problem"
pass "recovery message says that the alert has ended"
check "'private@example.test' not in json.dumps(s['discord'])" || fail "a label value leaked into a message"
pass "unlisted labels are not sent"
check "'Watchdog' not in json.dumps(s['discord'])" || fail "Watchdog was sent to Discord"
pass "heartbeat is not sent to Discord"

mock /discord-status/429 >/dev/null
send_alert TestRateLimited warning
wait_for 20 "$(got WARNING TestRateLimited 429)" "Discord rate limit is received"
mock /discord-status/204 >/dev/null
wait_for 40 "$(got WARNING TestRateLimited)" "alert is delivered after a rate limit"

compose stop prometheus >/dev/null 2>&1
wait_for 60 "$SILENT" "heartbeat stops when Prometheus stops"
compose start prometheus >/dev/null 2>&1
wait_for 40 "$ALIVE" "heartbeat recovers with Prometheus"

compose stop alertmanager >/dev/null 2>&1
wait_for 30 "$SILENT" "heartbeat stops when Alertmanager stops"
compose start alertmanager >/dev/null 2>&1
wait_for 40 "$ALIVE" "heartbeat recovers with Alertmanager"

mock /discord-status/500 >/dev/null
send_alert TestOutage critical
wait_for 20 "$(got CRITICAL TestOutage 500)" "Discord outage is received"
wait_for 60 "$SILENT" "heartbeat stops while Discord delivery fails"
mock /discord-status/204 >/dev/null
wait_for 30 "$(got CRITICAL TestOutage)" "alert is delivered after a Discord outage"

if compose logs 2>&1 | grep -q "$TOKEN"; then fail "a webhook secret appears in container logs"; fi
pass "webhook secrets are not logged"

started=$(docker inspect --format '{{.State.StartedAt}}' "$PROJECT-app")
compose down -v --timeout 2 >/dev/null 2>&1
docker exec "$PROJECT-app" wget -qO /dev/null http://127.0.0.1:8080/ || fail "application stopped with monitoring"
[ "$started" = "$(docker inspect --format '{{.State.StartedAt}}' "$PROJECT-app")" ] || fail "application restarted"
pass "removing monitoring leaves the application running"
