#!/bin/bash
# Auto-deploy: checks GHCR for new images and restarts if updated
# Run via cron every 2 minutes: */2 * * * * /opt_2/giki-wallet/deploy.sh >> /opt_2/giki-wallet/deploy.log 2>&1

set -euo pipefail

PROJECT_DIR="/opt_2/giki-wallet"
COMPOSE_FILE="${COMPOSE_FILE:-docker-compose.yml}"
# Application images whose digest changes should trigger a deploy (derived from compose).
APP_IMAGE_PATTERN='giki-wallet-(backend|frontend|nginx|migrations)'

cd "$PROJECT_DIR"

compose_images() {
  docker compose -f "$COMPOSE_FILE" config --images
}

compose_output=""
if ! compose_output="$(compose_images 2>&1)"; then
  echo "[$(date)] ERROR: docker compose config --images failed; skipping deploy" >&2
  printf '%s\n' "$compose_output" >&2
  exit 1
fi

mapfile -t IMAGES < <(printf '%s\n' "$compose_output" | grep -E "$APP_IMAGE_PATTERN" | sort -u)
if [ "${#IMAGES[@]}" -eq 0 ]; then
  echo "[$(date)] ERROR: no application images matched in $COMPOSE_FILE (pattern: $APP_IMAGE_PATTERN)" >&2
  exit 1
fi

echo "[$(date)] Monitoring ${#IMAGES[@]} image(s): ${IMAGES[*]}"

image_digest() {
  local img=$1
  local allow_missing=${2:-0}
  local digest=""

  if ! digest=$(docker inspect --format='{{index .RepoDigests 0}}' "$img" 2>/dev/null); then
    if [ "$allow_missing" = 1 ]; then
      echo "none"
      return 0
    fi
    echo "[$(date)] ERROR: failed to inspect image $img" >&2
    return 1
  fi

  if [ -z "$digest" ]; then
    echo "none"
  else
    echo "$digest"
  fi
}

# Capture current digests
declare -A OLD_DIGESTS
for img in "${IMAGES[@]}"; do
  OLD_DIGESTS["$img"]=$(image_digest "$img" 1)
done

# Pull all images
if ! docker compose -f "$COMPOSE_FILE" pull --quiet; then
  echo "[$(date)] ERROR: docker compose pull failed; skipping deploy" >&2
  exit 1
fi

# Check if anything changed
declare -A CHANGED_IMAGES=()
ANY_CHANGED=false
for img in "${IMAGES[@]}"; do
  if ! NEW=$(image_digest "$img"); then
    echo "[$(date)] ERROR: image inspection failed after pull; skipping deploy" >&2
    exit 1
  fi
  if [ "${OLD_DIGESTS[$img]}" != "$NEW" ]; then
    echo "[$(date)] Image changed: $img (${OLD_DIGESTS[$img]} -> $NEW)"
    CHANGED_IMAGES["$img"]=1
    ANY_CHANGED=true
  fi
done

if [ "$ANY_CHANGED" = false ]; then
  echo "[$(date)] No changes."
  exit 0
fi

echo "[$(date)] New images detected, deploying..."

APP_ROLLOUT=false
NGINX_IMAGE_CHANGED=false
for img in "${!CHANGED_IMAGES[@]}"; do
  if [[ "$img" == *giki-wallet-nginx* ]]; then
    NGINX_IMAGE_CHANGED=true
  else
    APP_ROLLOUT=true
  fi
done

if [ "$APP_ROLLOUT" = true ]; then
  docker compose -f "$COMPOSE_FILE" up -d --no-deps backend frontend migrations
fi

if [ "$NGINX_IMAGE_CHANGED" = true ]; then
  docker compose -f "$COMPOSE_FILE" up -d --no-deps nginx
elif [ "$APP_ROLLOUT" = true ]; then
  docker compose -f "$COMPOSE_FILE" restart nginx
fi

docker image prune -f
echo "[$(date)] Deploy complete."