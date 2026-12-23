#!/bin/bash
# Auto-deploy: checks GHCR for new images and rolls them out
# Run via cron every 2 minutes: */2 * * * * /opt_2/giki-wallet/deploy.sh >> /opt_2/giki-wallet/deploy.log 2>&1
#
# A deployment is needed when a container does not match its pulled image or is
# not in a good state, or when the previous deployment did not finish. The
# pending marker records the last case: it is created before the first change
# and removed only after every step succeeds, so a failed or interrupted
# deployment is retried even if no new image is published.

set -euo pipefail

PROJECT_DIR="${PROJECT_DIR:-/opt_2/giki-wallet}"
COMPOSE_FILE="${COMPOSE_FILE:-docker-compose.yml}"
MIGRATION_TIMEOUT="${MIGRATION_TIMEOUT:-600}"
READY_TIMEOUT="${READY_TIMEOUT:-180}"
PENDING_FILE=".deploy-pending"
LOCK_FILE=".deploy.lock"
SERVICES=(migrations backend frontend nginx)

log() {
  echo "[$(date)] $*"
}

fail() {
  log "ERROR: $*" >&2
  if [ -f "$PENDING_FILE" ]; then
    log "Deployment is still pending and will be retried on the next run." >&2
  fi
  exit 1
}

compose() {
  docker compose -f "$COMPOSE_FILE" "$@"
}

# Print the ID of a service's container, or nothing if it has none.
container_id() {
  local ids id oneoff
  ids=$(compose ps -a -q "$1") || return 1
  for id in $ids; do
    # Skip containers left behind by "docker compose run".
    oneoff=$(docker inspect --format '{{index .Config.Labels "com.docker.compose.oneoff"}}' "$id") || return 1
    if [ "$oneoff" != "True" ]; then
      echo "$id"
      return 0
    fi
  done
}

# Print why a service needs deploying, or nothing if it is up to date.
deploy_reason() {
  local service=$1 desired id info image status exit_code health
  desired=$(docker image inspect --format '{{.Id}}' "${IMAGES[$service]}") || return 1
  id=$(container_id "$service") || return 1
  if [ -z "$id" ]; then
    echo "no container"
    return 0
  fi

  info=$(docker inspect --format '{{.Image}} {{.State.Status}} {{.State.ExitCode}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$id") || return 1
  read -r image status exit_code health <<<"$info"

  if [ "$image" != "$desired" ]; then
    echo "image changed ($image -> $desired)"
  elif [ "$service" = migrations ]; then
    if [ "$status" != exited ] || [ "$exit_code" != 0 ]; then
      echo "last run did not succeed ($status, exit code $exit_code)"
    fi
  elif [ "$status" != running ]; then
    echo "not running ($status)"
  elif [ "$health" = unhealthy ]; then
    echo "unhealthy"
  fi
}

# Wait for the migrations container to stop, then check its exit code.
wait_for_migrations() {
  local id exit_code status=0
  id=$(container_id migrations) || fail "could not find the migrations container"
  [ -n "$id" ] || fail "the migrations container does not exist"

  exit_code=$(timeout "$MIGRATION_TIMEOUT" docker wait "$id") || status=$?
  if [ "$status" -eq 124 ]; then
    fail "migrations did not finish within ${MIGRATION_TIMEOUT}s; backend not updated"
  elif [ "$status" -ne 0 ]; then
    fail "could not wait for migrations; backend not updated"
  elif [ "$exit_code" != 0 ]; then
    fail "migrations failed with exit code $exit_code; backend not updated"
  fi
}

run_migrations() {
  local id status
  # Recreating the container would kill a migration left running by an
  # interrupted or timed-out deployment, so let that one finish first.
  id=$(container_id migrations) || fail "could not find the migrations container"
  if [ -n "$id" ]; then
    status=$(docker inspect --format '{{.State.Status}}' "$id") || fail "could not inspect the migrations container"
    if [ "$status" = running ]; then
      log "Waiting for a migration that is already running..."
      wait_for_migrations
    fi
  fi

  # Only the migrations service is selected, so the running backend is untouched.
  compose up -d --no-deps migrations || fail "could not start migrations; backend not updated"
  wait_for_migrations
}

cd "$PROJECT_DIR"

# The lock is released when this process and its children exit, even if killed.
exec 9>"$LOCK_FILE"
lock_status=0
flock -n -E 75 9 || lock_status=$?
if [ "$lock_status" -eq 75 ]; then
  log "Another deployment is already running; skipping."
  exit 0
elif [ "$lock_status" -ne 0 ]; then
  fail "could not acquire $LOCK_FILE; skipping deploy"
fi

# Application images are derived from compose so they cannot drift from it.
if ! compose_output="$(compose config --images 2>&1)"; then
  printf '%s\n' "$compose_output" >&2
  fail "docker compose config --images failed; skipping deploy"
fi

declare -A IMAGES=()
while IFS= read -r img; do
  if [[ "$img" =~ giki-wallet-(backend|frontend|nginx|migrations)(:|@|$) ]]; then
    IMAGES["${BASH_REMATCH[1]}"]="$img"
  fi
done <<<"$compose_output"
for service in "${SERVICES[@]}"; do
  [ -n "${IMAGES[$service]:-}" ] || fail "no $service image found in $COMPOSE_FILE"
done

compose pull --quiet || fail "docker compose pull failed; skipping deploy"

APP_ROLLOUT=false
NGINX_ROLLOUT=false
NGINX_RESTART=true
for service in "${SERVICES[@]}"; do
  reason=$(deploy_reason "$service") || fail "image or container inspection failed after pull; skipping deploy"
  [ -n "$reason" ] || continue
  log "$service: $reason"
  if [ "$service" = nginx ]; then
    NGINX_ROLLOUT=true
    if [[ "$reason" == "image changed"* || "$reason" == "no container" ]]; then
      NGINX_RESTART=false
    fi
  else
    APP_ROLLOUT=true
  fi
done

if [ -f "$PENDING_FILE" ]; then
  log "The previous deployment did not finish; retrying."
  APP_ROLLOUT=true
fi

if [ "$APP_ROLLOUT" = false ] && [ "$NGINX_ROLLOUT" = false ]; then
  log "No changes."
  exit 0
fi

date >"$PENDING_FILE" || fail "could not write $PENDING_FILE; skipping deploy"
log "Deploying..."

if [ "$APP_ROLLOUT" = true ]; then
  run_migrations
  log "Migrations completed."
  compose up -d --no-deps --wait --wait-timeout "$READY_TIMEOUT" backend frontend ||
    fail "backend or frontend did not become ready"
fi

# Nginx resolves the backend address at startup, so it must restart after the
# backend is replaced. A changed image or missing container is handled by "up".
if [ "$NGINX_RESTART" = true ]; then
  compose restart nginx || fail "nginx restart failed"
fi
compose up -d --no-deps --wait --wait-timeout "$READY_TIMEOUT" nginx || fail "nginx did not become ready"

rm -f "$PENDING_FILE" || fail "could not remove $PENDING_FILE"
log "Deploy complete."

docker image prune -f || log "WARNING: image prune failed"
