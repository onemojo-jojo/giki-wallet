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

mapfile -t IMAGES < <(compose_images | grep -E "$APP_IMAGE_PATTERN" | sort -u)
if [ "${#IMAGES[@]}" -eq 0 ]; then
  echo "[$(date)] ERROR: no application images matched in $COMPOSE_FILE (pattern: $APP_IMAGE_PATTERN)" >&2
  exit 1
fi

echo "[$(date)] Monitoring ${#IMAGES[@]} image(s): ${IMAGES[*]}"

# Capture current digests
declare -A OLD_DIGESTS
for img in "${IMAGES[@]}"; do
  OLD_DIGESTS["$img"]=$(docker inspect --format='{{index .RepoDigests 0}}' "$img" 2>/dev/null || echo "none")
done

# Pull all images
if ! docker compose -f "$COMPOSE_FILE" pull --quiet; then
  echo "[$(date)] ERROR: docker compose pull failed; skipping deploy" >&2
  exit 1
fi

# Check if anything changed
CHANGED=false
for img in "${IMAGES[@]}"; do
  NEW=$(docker inspect --format='{{index .RepoDigests 0}}' "$img" 2>/dev/null || echo "none")
  if [ "${OLD_DIGESTS[$img]}" != "$NEW" ]; then
    echo "[$(date)] Image changed: $img (${OLD_DIGESTS[$img]} -> $NEW)"
    CHANGED=true
  fi
done

if [ "$CHANGED" = true ]; then
    echo "[$(date)] New images detected, deploying..."
    docker compose -f "$COMPOSE_FILE" up -d --no-deps backend frontend migrations
    docker compose -f "$COMPOSE_FILE" restart nginx
    docker image prune -f
    echo "[$(date)] Deploy complete."
else
    echo "[$(date)] No changes."
fi