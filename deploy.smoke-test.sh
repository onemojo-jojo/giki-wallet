#!/bin/bash
# Smoke tests for deploy.sh (mocked docker). Run from repo root: ./deploy.smoke-test.sh
# Uses the real docker binary from PATH (detected before mocks are installed). Override with REAL_DOCKER if needed.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")" && pwd)"
ORIGINAL_PATH="$PATH"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf "$TEST_DIR"' EXIT

resolve_real_docker() {
  local candidate=""

  if [ -n "${REAL_DOCKER:-}" ]; then
    candidate="$REAL_DOCKER"
  else
    PATH="$ORIGINAL_PATH"
    if ! candidate="$(command -v docker 2>/dev/null)"; then
      echo "ERROR: Could not find docker in PATH. Install Docker or set REAL_DOCKER to the real docker executable." >&2
      exit 1
    fi
  fi

  if [ ! -e "$candidate" ]; then
    echo "ERROR: Docker executable not found: $candidate" >&2
    exit 1
  fi
  if [ ! -x "$candidate" ]; then
    echo "ERROR: Docker executable is not executable: $candidate" >&2
    exit 1
  fi

  REAL_DOCKER="$candidate"
}

resolve_real_docker

cp "$REPO_ROOT/docker-compose.yml" "$TEST_DIR/"

BIN_DIR="$TEST_DIR/bin"
mkdir -p "$BIN_DIR" "$TEST_DIR/digests" "$TEST_DIR/state"
ACTION_LOG="$TEST_DIR/actions.log"
COMPOSE_FAIL_FLAG="$TEST_DIR/compose-fail"
PULL_FAIL_FLAG="$TEST_DIR/pull-fail"
INSPECT_FAIL_FLAG="$TEST_DIR/inspect-fail-after-pull"
REAL_DOCKER_PATH="$TEST_DIR/real-docker-bin"
printf '%s' "$REAL_DOCKER" >"$REAL_DOCKER_PATH"
declare -A PENDING_DIGEST_UPDATES=()

digest_file() {
  local img=$1
  echo "$TEST_DIR/digests/$(echo "$img" | tr '/:' '__')"
}

get_digest() {
  local f
  f="$(digest_file "$1")"
  if [ -f "$f" ]; then
    cat "$f"
  else
    echo "sha256:base"
  fi
}

set_digest() {
  printf '%s' "$2" >"$(digest_file "$1")"
}

log_action() {
  echo "$1" >>"$ACTION_LOG"
}

write_mock_docker() {
  cat >"$BIN_DIR/docker" <<'MOCK'
#!/bin/bash
TEST_DIR="__TEST_DIR__"
REAL_DOCKER_PATH="__REAL_DOCKER_PATH__"
REAL_DOCKER="$(cat "$REAL_DOCKER_PATH")"
ACTION_LOG="__ACTION_LOG__"
COMPOSE_FAIL_FLAG="__COMPOSE_FAIL_FLAG__"
PULL_FAIL_FLAG="__PULL_FAIL_FLAG__"
INSPECT_FAIL_FLAG="__INSPECT_FAIL_FLAG__"

digest_file() {
  local img=$1
  echo "$TEST_DIR/digests/$(echo "$img" | tr '/:' '__')"
}

get_digest() {
  local f
  f="$(digest_file "$1")"
  if [ -f "$f" ]; then
    cat "$f"
  else
    echo "sha256:base"
  fi
}

if [ "$1" = "inspect" ]; then
  img="${@: -1}"
  if [ -f "$INSPECT_FAIL_FLAG" ]; then
    exit 1
  fi
  d="$(get_digest "$img")"
  echo "${d}@sha256:${d#sha256:}"
  exit 0
fi

if [ "$1" = "compose" ]; then
  shift
  if [[ "$*" == *"config"* && "$*" == *"--images"* ]]; then
    if [ -f "$COMPOSE_FAIL_FLAG" ]; then
      echo "compose config failed" >&2
      exit 1
    fi
    exec "$REAL_DOCKER" compose "$@"
  fi
  if [[ "$*" == *"pull"* ]]; then
    if [ -f "$PULL_FAIL_FLAG" ]; then
      exit 1
    fi
    if [ -f "$TEST_DIR/pending-updates" ]; then
      while IFS= read -r line || [ -n "$line" ]; do
        [ -z "$line" ] && continue
        img="${line%%=*}"
        digest="${line#*=}"
        printf '%s' "$digest" >"$(digest_file "$img")"
      done <"$TEST_DIR/pending-updates"
      rm -f "$TEST_DIR/pending-updates"
    fi
    exit 0
  fi
  if [[ "$*" == *"up"* ]]; then
    echo "$*" >>"$ACTION_LOG"
    exit 0
  fi
  if [[ "$*" == *"restart"* ]]; then
    echo "$*" >>"$ACTION_LOG"
    exit 0
  fi
fi

if [ "$1" = "image" ]; then
  exit 0
fi

echo "unexpected docker: $*" >&2
exit 1
MOCK
  sed -i "s|__TEST_DIR__|$TEST_DIR|g; s|__REAL_DOCKER_PATH__|$REAL_DOCKER_PATH|g; s|__ACTION_LOG__|$ACTION_LOG|g; s|__COMPOSE_FAIL_FLAG__|$COMPOSE_FAIL_FLAG|g; s|__PULL_FAIL_FLAG__|$PULL_FAIL_FLAG|g; s|__INSPECT_FAIL_FLAG__|$INSPECT_FAIL_FLAG|g" "$BIN_DIR/docker"
  chmod +x "$BIN_DIR/docker"
}

run_deploy() {
  sed "s|PROJECT_DIR=\"/opt_2/giki-wallet\"|PROJECT_DIR=\"$TEST_DIR\"|" "$REPO_ROOT/deploy.sh"
}

reset_state() {
  rm -f "$ACTION_LOG" "$COMPOSE_FAIL_FLAG" "$PULL_FAIL_FLAG" "$INSPECT_FAIL_FLAG" "$TEST_DIR/pending-updates"
  rm -rf "$TEST_DIR/digests"
  mkdir -p "$TEST_DIR/digests"
}

schedule_pull_update() {
  local img=$1
  local digest=$2
  echo "$img=$digest" >>"$TEST_DIR/pending-updates"
}

assert_no_actions() {
  if [ -f "$ACTION_LOG" ]; then
    echo "expected no deploy actions, got: $(cat "$ACTION_LOG")" >&2
    exit 1
  fi
}

assert_action_contains() {
  local needle=$1
  if [ ! -f "$ACTION_LOG" ] || ! grep -qF "$needle" "$ACTION_LOG"; then
    echo "expected action containing: $needle" >&2
    echo "actions: $(cat "$ACTION_LOG" 2>/dev/null || true)" >&2
    exit 1
  fi
}

assert_action_not_contains() {
  local needle=$1
  if [ -f "$ACTION_LOG" ] && grep -qF "$needle" "$ACTION_LOG"; then
    echo "unexpected action: $needle" >&2
    cat "$ACTION_LOG" >&2
    exit 1
  fi
}

write_mock_docker
export PATH="$BIN_DIR:$PATH"

pass() { echo "PASS: $1"; }

echo "== 1. No image changed =="
reset_state
OUTPUT="$(run_deploy | bash)"
echo "$OUTPUT" | grep -q "No changes."
assert_no_actions
pass "no deployment when unchanged"

echo "== 2. Backend changed =="
reset_state
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-backend:latest" "sha256:backend-new"
OUTPUT="$(run_deploy | bash)"
assert_action_contains "up -d --no-deps backend frontend migrations"
assert_action_contains "restart nginx"
assert_action_not_contains "up -d --no-deps nginx"
pass "backend rollout + nginx restart"

echo "== 3. Frontend changed =="
reset_state
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-frontend:latest" "sha256:frontend-new"
OUTPUT="$(run_deploy | bash)"
assert_action_contains "up -d --no-deps backend frontend migrations"
assert_action_contains "restart nginx"
assert_action_not_contains "up -d --no-deps nginx"
pass "frontend rollout + nginx restart"

echo "== 4. Nginx changed only =="
reset_state
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-nginx:latest" "sha256:nginx-new"
OUTPUT="$(run_deploy | bash)"
assert_action_contains "up -d --no-deps nginx"
assert_action_not_contains "up -d --no-deps backend frontend migrations"
assert_action_not_contains "restart nginx"
pass "nginx recreated via compose up"

echo "== 5. Migrations changed =="
reset_state
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-migrations:latest" "sha256:migrations-new"
OUTPUT="$(run_deploy | bash)"
assert_action_contains "up -d --no-deps backend frontend migrations"
assert_action_contains "restart nginx"
pass "migrations rollout sequence preserved"

echo "== 6. Multiple images changed =="
reset_state
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-backend:latest" "sha256:backend-new"
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-nginx:latest" "sha256:nginx-new"
OUTPUT="$(run_deploy | bash)"
assert_action_contains "up -d --no-deps backend frontend migrations"
assert_action_contains "up -d --no-deps nginx"
assert_action_not_contains "restart nginx"
pass "multiple services updated"

echo "== 7. Pull failure =="
reset_state
touch "$PULL_FAIL_FLAG"
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-backend:latest" "sha256:backend-new"
set +e
OUTPUT="$(run_deploy | bash 2>&1)"
STATUS=$?
set -e
[ "$STATUS" -ne 0 ]
echo "$OUTPUT" | grep -q "docker compose pull failed"
assert_no_actions
pass "pull failure aborts deploy"

echo "== 8. Compose configuration failure =="
reset_state
touch "$COMPOSE_FAIL_FLAG"
set +e
OUTPUT="$(run_deploy | bash 2>&1)"
STATUS=$?
set -e
[ "$STATUS" -ne 0 ]
echo "$OUTPUT" | grep -q "docker compose config --images failed"
assert_no_actions
pass "compose failure aborts deploy"

echo "== 9. Image inspection failure =="
reset_state
touch "$INSPECT_FAIL_FLAG"
schedule_pull_update "ghcr.io/onemojo-jojo/giki-wallet-backend:latest" "sha256:backend-new"
set +e
OUTPUT="$(run_deploy | bash 2>&1)"
STATUS=$?
set -e
[ "$STATUS" -ne 0 ]
echo "$OUTPUT" | grep -q "image inspection failed after pull"
assert_no_actions
pass "inspect failure aborts deploy"

echo ""
echo "All deploy.smoke-test.sh scenarios passed."