#!/bin/bash
# Smoke tests for deploy.sh against a simulated Docker. Run: ./deploy.smoke-test.sh
#
# No Docker daemon is needed: containers, images and health are files in a
# temporary directory. Image names are read from docker-compose.yml, or from the
# real Compose CLI if REAL_DOCKER is set to a docker executable.
# flock is simulated only where it is not installed (Git Bash).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")" && pwd)"
TEST_DIR="$(mktemp -d)"
trap 'rm -rf "$TEST_DIR"' EXIT

BIN_DIR="$TEST_DIR/bin"
PROJECT="$TEST_DIR/project"
SIM="$TEST_DIR/sim"
ACTION_LOG="$TEST_DIR/actions.log"
MARKER="$PROJECT/.deploy-pending"
mkdir -p "$BIN_DIR" "$PROJECT"
cp "$REPO_ROOT/docker-compose.yml" "$PROJECT/"

if [ -n "${REAL_DOCKER:-}" ]; then
  "$REAL_DOCKER" compose -f "$PROJECT/docker-compose.yml" config --images >"$TEST_DIR/images"
else
  sed -nE 's/^ +image: *([^[:space:]]+).*/\1/p' "$PROJECT/docker-compose.yml" >"$TEST_DIR/images"
fi

# Simulated state:
#   sim/image/<service>      image ID that the tag points to
#   sim/remote/<service>     image ID that the next pull will fetch
#   sim/container/<service>  "<image ID> <status> <exit code> <health>"
#   sim/fail/<step>          makes that step fail
cat >"$BIN_DIR/docker" <<'MOCK'
#!/bin/bash
set -eu
SIM="$TEST_DIR/sim"
failing() { [ -f "$SIM/fail/$1" ]; }
act() { echo "$*" >>"$ACTION_LOG"; }
unexpected() { echo "unexpected docker: $*" >&2; exit 1; }
args="$*"

up_service() {
  local svc=$1 want image="" status="" code="" health=""
  want=$(<"$SIM/image/$svc")
  [ ! -f "$SIM/container/$svc" ] || read -r image status code health <"$SIM/container/$svc"
  if [ "$image" = "$want" ] && [ "$status" = running ]; then return 0; fi
  [ "$image" = "$want" ] || act "replaced $svc"
  case "$svc" in
    migrations) echo "$want running 0 none" ;;
    frontend) echo "$want running 0 none" ;;
    *) echo "$want running 0 healthy" ;;
  esac >"$SIM/container/$svc"
}

case "$args" in
  "compose -f docker-compose.yml "*) ;;
  "image inspect "*)
    ! failing inspect || exit 1
    svc="${args##*giki-wallet-}"
    cat "$SIM/image/${svc%%:*}"
    exit 0 ;;
  "image prune -f") act prune; ! failing prune; exit ;;
  "inspect "*)
    svc="${args##* cid-}"
    read -r image status code health <"$SIM/container/$svc"
    case "$args" in
      *oneoff*) echo "False" ;;
      *.Image*) echo "$image $status $code $health" ;;
      *.State.Status*) echo "$status" ;;
      *) unexpected "$args" ;;
    esac
    exit 0 ;;
  "wait cid-migrations")
    act "wait migrations"
    if failing migration-hang; then exec sleep 30; fi
    read -r image status code health <"$SIM/container/migrations"
    code=0
    ! failing migration || code=1
    echo "$image exited $code none" >"$SIM/container/migrations"
    act "migrations exited $code"
    echo "$code"
    exit 0 ;;
  *) unexpected "$args" ;;
esac

args="${args#compose -f docker-compose.yml }"
case "$args" in
  "config --images")
    ! failing config || { echo "invalid compose file" >&2; exit 1; }
    cat "$TEST_DIR/images" ;;
  "pull --quiet")
    ! failing pull || exit 1
    for f in "$SIM"/remote/*; do [ ! -f "$f" ] || mv "$f" "$SIM/image/"; done ;;
  "ps -a -q "*)
    svc="${args##* }"
    [ ! -f "$SIM/container/$svc" ] || echo "cid-$svc" ;;
  "restart nginx")
    act "restart nginx"
    ! failing nginx-restart ;;
  "up -d --no-deps "*)
    act "$args"
    services="${args#up -d --no-deps }"
    services="${services#--wait --wait-timeout [0-9]* }"
    first="${services%% *}"
    ! failing "up-$first" || exit 1
    for svc in $services; do up_service "$svc"; done
    # Kill deploy.sh itself, as if the server went down mid-rollout.
    if failing "kill-$first"; then kill -9 "$PPID"; exit 1; fi
    if failing "unhealthy-$first"; then
      echo "$(<"$SIM/image/$first") running 0 unhealthy" >"$SIM/container/$first"
      exit 1
    fi ;;
  *) unexpected "compose $args" ;;
esac
MOCK
chmod +x "$BIN_DIR/docker"

REAL_FLOCK=true
if ! command -v flock >/dev/null; then
  REAL_FLOCK=false
  cat >"$BIN_DIR/flock" <<'MOCK'
#!/bin/bash
[ "$*" = "-n -E 75 9" ] || exit 1
[ ! -f "$TEST_DIR/sim/fail/locked" ] || exit 75
MOCK
  chmod +x "$BIN_DIR/flock"
fi

export PATH="$BIN_DIR:$PATH" TEST_DIR ACTION_LOG PROJECT_DIR="$PROJECT" COMPOSE_FILE=docker-compose.yml

# Every container is healthy and runs image "<service>-v1".
reset_state() {
  local svc
  rm -rf "$SIM" "$ACTION_LOG" "$MARKER"
  mkdir -p "$SIM"/{image,remote,container,fail}
  for svc in migrations backend frontend nginx; do echo "$svc-v1" >"$SIM/image/$svc"; done
  echo "migrations-v1 exited 0 none" >"$SIM/container/migrations"
  echo "backend-v1 running 0 healthy" >"$SIM/container/backend"
  echo "frontend-v1 running 0 none" >"$SIM/container/frontend"
  echo "nginx-v1 running 0 healthy" >"$SIM/container/nginx"
}

publish() { local svc; for svc in "$@"; do echo "$svc-v2" >"$SIM/remote/$svc"; done; }
break_step() { touch "$SIM/fail/$1"; }
fix_step() { rm "$SIM/fail/$1"; }

deploy() {
  : >"$ACTION_LOG"
  STATUS=0
  OUTPUT="$(bash "$REPO_ROOT/deploy.sh" 2>&1 </dev/null)" || STATUS=$?
}

die() {
  printf 'FAIL: %s\n--- exit %s, output:\n%s\n--- actions:\n%s\n' "$1" "$STATUS" "$OUTPUT" "$(<"$ACTION_LOG")" >&2
  exit 1
}
expect_output() { [[ "$OUTPUT" == *"$1"* ]] || die "expected output: $1"; }
expect_action() { [[ "$(<"$ACTION_LOG")" == *"$1"* ]] || die "expected action: $1"; }
expect_no_action() { [[ "$(<"$ACTION_LOG")" != *"$1"* ]] || die "unexpected action: $1"; }
expect_order() { [[ "$(<"$ACTION_LOG")" == *"$1"*"$2"* ]] || die "expected '$1' before '$2'"; }
expect_container() { [[ "$(<"$SIM/container/$1")" == "$2"* ]] || die "expected $1 container: $2"; }

expect_success() {
  [ "$STATUS" -eq 0 ] || die "expected success"
  expect_output "Deploy complete."
  [ ! -f "$MARKER" ] || die "marker left after a successful deployment"
}
expect_pending_failure() {
  [ "$STATUS" -ne 0 ] || die "expected failure"
  [[ "$OUTPUT" != *"Deploy complete."* ]] || die "reported success after a failure"
  [ -f "$MARKER" ] || die "marker missing after a failed deployment"
}
expect_no_deploy() {
  [ ! -s "$ACTION_LOG" ] || die "expected no deployment actions"
  [ ! -f "$MARKER" ] || die "unexpected marker"
}
expect_no_changes() {
  [ "$STATUS" -eq 0 ] || die "expected success"
  expect_output "No changes."
  expect_no_deploy
}

APP_UP="up -d --no-deps --wait --wait-timeout 180 backend frontend"
NGINX_UP="up -d --no-deps --wait --wait-timeout 180 nginx"
COUNT=0
pass() { COUNT=$((COUNT + 1)); echo "PASS $COUNT: $1"; }

# --- Image detection ---

reset_state
deploy
expect_no_changes
pass "no image changed: nothing deployed"

for svc in backend frontend migrations; do
  reset_state
  publish "$svc"
  deploy
  expect_success
  expect_container "$svc" "$svc-v2"
  expect_order "migrations exited 0" "$APP_UP"
  expect_order "$APP_UP" "restart nginx"
  expect_no_action "replaced nginx"
  pass "$svc changed: app rollout, then nginx restart"
done

reset_state
publish nginx
deploy
expect_success
expect_action "replaced nginx"
expect_no_action "restart nginx"
expect_no_action "migrations"
expect_no_action "backend"
pass "nginx changed: only nginx recreated"

reset_state
publish backend nginx
deploy
expect_success
expect_order "replaced backend" "replaced nginx"
expect_no_action "restart nginx"
pass "backend and nginx changed: both updated, no extra restart"

# --- Failures before the rollout ---

for step in "pull:docker compose pull failed" "config:docker compose config --images failed" "inspect:inspection failed after pull"; do
  reset_state
  publish backend
  break_step "${step%%:*}"
  deploy
  [ "$STATUS" -ne 0 ] || die "expected failure"
  expect_output "${step#*:}"
  expect_no_deploy
  pass "${step%%:*} failure: nothing deployed"
done

# --- Failed rollout, then retry with the same image ---

reset_state
publish backend
break_step up-backend
deploy
expect_pending_failure
expect_container backend "backend-v1"
[ "$(<"$SIM/image/backend")" = backend-v2 ] || die "the image was not pulled"
expect_no_action "nginx"
pass "rollout failure: marked pending, no success reported"

deploy # still broken, no new image
expect_pending_failure
expect_action "$APP_UP"
pass "rollout still failing: retried and still pending"

fix_step up-backend
deploy
expect_success
expect_output "retrying"
expect_container backend "backend-v2 running"
expect_order "$APP_UP" "restart nginx"
pass "same image retried: succeeds and marker removed"

deploy
expect_no_changes
pass "run after a successful retry: nothing deployed"

# --- Migrations ---

reset_state
publish backend migrations
break_step migration
deploy
expect_pending_failure
expect_output "migrations failed with exit code 1"
expect_container backend "backend-v1 running"
expect_no_action "backend"
expect_no_action "nginx"
fix_step migration
deploy
expect_success
expect_container backend "backend-v2"
expect_order "migrations exited 0" "replaced backend"
pass "migration failure: old backend kept, retried next run"

reset_state
publish backend migrations
break_step migration-hang
MIGRATION_TIMEOUT=1 deploy
expect_pending_failure
expect_output "migrations did not finish within 1s"
expect_container backend "backend-v1 running"
expect_no_action "backend"
publish migrations
echo migrations-v3 >"$SIM/remote/migrations"
fix_step migration-hang
deploy
expect_success
expect_output "Waiting for a migration that is already running"
expect_order "migrations exited 0" "replaced migrations"
expect_container backend "backend-v2"
pass "migration timeout: old backend kept, running migration not killed by the retry"

# --- Nginx, health and interruption ---

reset_state
publish backend
break_step nginx-restart
deploy
expect_pending_failure
expect_container backend "backend-v2 running"
fix_step nginx-restart
deploy
expect_success
expect_action "restart nginx"
pass "nginx restart failure: retried although every image matches"

reset_state
publish backend
break_step unhealthy-backend
deploy
expect_pending_failure
expect_output "did not become ready"
expect_no_action "nginx"
fix_step unhealthy-backend
deploy
expect_success
pass "unhealthy backend: not reported as deployed, retried"

reset_state
publish backend
break_step kill-backend
deploy
[ "$STATUS" -eq 137 ] || die "expected deploy.sh to be killed"
expect_pending_failure
expect_container backend "backend-v2 running"
fix_step kill-backend
deploy
expect_success
expect_action "restart nginx"
pass "killed mid-rollout: finished on the next run"

for state in "missing:no container" "exited 1 none:not running (exited)" "running 0 unhealthy:unhealthy"; do
  reset_state
  if [ "${state%%:*}" = missing ]; then
    rm "$SIM/container/backend"
  else
    echo "backend-v1 ${state%%:*}" >"$SIM/container/backend"
  fi
  deploy
  expect_success
  expect_output "backend: ${state#*:}"
  expect_action "$APP_UP"
  pass "backend ${state#*:}, same image: deployed"
done

reset_state
rm "$SIM/container/nginx"
deploy
expect_success
expect_action "$NGINX_UP"
expect_no_action "restart nginx"
pass "nginx container missing: created, not restarted"

# --- Overlapping runs ---

reset_state
publish backend
if [ "$REAL_FLOCK" = true ]; then
  exec 8>"$PROJECT/.deploy.lock"
  flock 8
else
  break_step locked
fi
deploy
[ "$STATUS" -eq 0 ] || die "expected a clean exit"
expect_output "Another deployment is already running"
expect_no_deploy
[ -f "$SIM/remote/backend" ] || die "images were pulled while locked"
if [ "$REAL_FLOCK" = true ]; then exec 8>&-; else fix_step locked; fi
deploy
expect_success
pass "overlapping run: skipped, then deploys once unlocked (real flock: $REAL_FLOCK)"

echo ""
echo "All $COUNT deploy.smoke-test.sh scenarios passed."
