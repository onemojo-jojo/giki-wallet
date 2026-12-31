#!/bin/bash
# Tests giki-host-status.sh against a simulated Docker. No Docker daemon is needed.
set -euo pipefail

cd "$(dirname "$0")/.."
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
mkdir "$TMP/bin" "$TMP/out"
export SIM="$TMP" DEPLOY_LOG="$TMP/deploy.log" OUTPUT_DIR="$TMP/out" REQUIRED="giki_wallet_db giki_wallet_backend"
OUT="$TMP/out/giki_host.prom"

cat >"$TMP/bin/docker" <<'SH'
#!/bin/bash
[ ! -e "$SIM/broken" ] || exit 1
case "$1" in
  ps) cut -d'|' -f1 "$SIM/containers" ;;
  inspect) cat "$SIM/containers"; [ ! -e "$SIM/vanished" ] ;;
esac
SH
chmod +x "$TMP/bin/docker"
# The script puts the system directories first, so the simulation is a function.
docker() { "$SIM/bin/docker" "$@"; }
timeout() { shift; "$@"; }
export -f docker timeout

run() { bash host/giki-host-status.sh; }
has() { grep -qxF "$1" "$OUT" || { echo "FAIL: missing: $1" >&2; cat "$OUT" >&2; exit 1; }; echo "ok: $1"; }
hasnt() { ! grep -q "$1" "$OUT" || { echo "FAIL: unexpected: $1" >&2; cat "$OUT" >&2; exit 1; }; echo "ok: no $1"; }

printf 1234567890 >"$TMP/be-json.log"
printf 12345 >"$TMP/be-json.log.1"
cat >"$TMP/containers" <<EOF
/giki_wallet_backend|running|unhealthy|7|always|$TMP/be-json.log
/giki_wallet_nginx|restarting|starting|3|unless-stopped|
/giki_wallet_migrations|exited|none|0|no|$TMP/be-json.log
EOF
now=$(date +%s)
cat >"$DEPLOY_LOG" <<EOF
[$(date -d "@$((now - 7200))")] No changes.
[$(LC_ALL=C date -d "@$((now - 3600))" '+%a %b %e %H:%M:%S PKT %Y')] Deploy complete.
Total reclaimed space: 0B
[$(date)] ERROR: docker compose pull failed; skipping deploy
EOF
run
has 'giki_container_running{container="giki_wallet_backend"} 1'
has 'giki_container_healthy{container="giki_wallet_backend"} 0'
has 'giki_container_restarts_total{container="giki_wallet_backend"} 7'
has 'giki_container_log_bytes{container="giki_wallet_backend"} 15'
has 'giki_container_running{container="giki_wallet_nginx"} 0'
has 'giki_container_healthy{container="giki_wallet_nginx"} 1'
has 'giki_container_running{container="giki_wallet_db"} 0' # required, but has no container
hasnt migrations
has "giki_deploy_last_success_timestamp_seconds $((now - 3600))"
has "giki_deploy_last_run_timestamp_seconds $(stat -c %Y "$DEPLOY_LOG")"

# A container that disappears between the two Docker commands does not matter.
touch "$TMP/vanished"; run; rm "$TMP/vanished"
has 'giki_container_running{container="giki_wallet_backend"} 1'

# What cannot be read is left out, not reported as zero.
echo '[some new format] Finished.' >"$DEPLOY_LOG"; run
hasnt giki_deploy_last_success; hasnt 'log_bytes{container="giki_wallet_nginx"}'
rm "$DEPLOY_LOG"; run
hasnt giki_deploy

# If Docker does not answer, the old file stays, so its age gives the problem away.
echo old >"$OUT"; touch "$TMP/broken"
if run; then echo "FAIL: succeeded without Docker" >&2; exit 1; fi
has old
echo "all passed"
