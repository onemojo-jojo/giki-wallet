#!/bin/bash
# Runs site-switch.sh in the image that the server uses, against a mock switch file.
# Needs Docker. Uses no real address.
set -euo pipefail
export MSYS_NO_PATHCONV=1

cd "$(dirname "$0")"
HERE=$(pwd -W 2>/dev/null || pwd)
N="giki-site-switch-test-$$"
cleanup() {
  docker rm -f "$N" "$N-mock" >/dev/null 2>&1 || true
  docker volume rm "$N" >/dev/null 2>&1 || true
  docker network rm "$N" >/dev/null 2>&1 || true
}
trap cleanup EXIT
logged() { grep -q "$1" <<<"$(docker logs "$N" 2>&1)"; }
fail() { echo "FAIL: $*" >&2; docker logs "$N" >&2; exit 1; }

docker network create "$N" >/dev/null
docker volume create "$N" >/dev/null
docker run -d --name "$N-mock" --network "$N" --network-alias mock python:3.13-alpine python -c '
import http.server, os, time
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/ping":
            open("/tmp/pings", "a").write("x"); status, body = 200, "OK"
        else:
            open("/tmp/reads", "a").write("x")
            # The number of "closed" answers left to give before the normal one.
            left = int(open("/tmp/closed").read()) if os.path.exists("/tmp/closed") else 0
            if left: open("/tmp/closed", "w").write(str(left - 1))
            status, body = ("200", "CLOSED") if left else open("/tmp/answer").read().split("|", 1)
        if status == "hang": time.sleep(30); return
        self.send_response(int(status)); self.end_headers(); self.wfile.write(body.encode())
    def log_message(self, *a): pass
http.server.ThreadingHTTPServer(("", 80), H).serve_forever()' >/dev/null
docker run --rm -v "$N:/v" --user root --entrypoint sh curlimages/curl:latest -c '
  mkdir /v/source /v/target /v/metrics
  echo main >/v/source/agg-main.conf; echo closed >/v/source/agg-bk.conf; echo page >/v/source/status.html'

start() {
  docker rm -f "$N" >/dev/null 2>&1 || true
  docker run -d --name "$N" --network "$N" --user root -v "$N:/v" -v "$HERE/site-switch.sh:/site-switch.sh:ro" \
    -e SOURCE_DIR=/v/source -e TARGET_DIR=/v/target -e METRICS_DIR=/v/metrics -e SITE_SWITCH_INTERVAL=1 \
    -e SITE_SWITCH_URL="${1-http://mock/secret-address}" -e SITE_SWITCH_HEARTBEAT_URL=http://mock/ping \
    --entrypoint sh curlimages/curl:latest /site-switch.sh >/dev/null
}
answer() { docker exec "$N-mock" sh -c "printf '%s' '$1' >/tmp/a && mv /tmp/a /tmp/answer && : >/tmp/reads"; }
reads() { docker exec "$N-mock" sh -c 'wc -c </tmp/reads'; }
wait_reads() { for _ in $(seq 60); do [ "$(reads)" -lt "$1" ] || return 0; sleep 0.5; done; fail "the switch is not being read"; }
show() { docker exec "$N" sh -c 'echo "$(cat /v/target/default.conf) $(ls /v/target | tr "\n" " ")$(awk "/^giki_site_switch_open/ {print \$2}" /v/metrics/giki_site_switch.prom)"'; }
OPEN="main default.conf 1"
CLOSED="closed default.conf status.html 0"
is() { [ "$(show)" = "$1" ] || fail "$2: $(show)"; echo "ok: $2"; }
becomes() { for _ in $(seq 40); do [ "$(show 2>/dev/null)" != "$1" ] || { echo "ok: $2"; return 0; }; sleep 0.5; done; fail "$2: $(show)"; }

answer '200|AUTH'; start
becomes "$OPEN" "opens on AUTH"

failures() { # expected state, its name
  local a
  for a in '404|Not Found' '429|Too Many Requests' '500|MAINTENANCE' '200|<html>Unauthorized</html>' '200|' '200|something else'; do
    answer "$a"; wait_reads 5; is "$1" "stays $2 on $a"
  done
}
failures "$OPEN" open
answer 'hang|'; wait_reads 1; sleep 12; is "$OPEN" "stays open when the download times out"

answer '200|AUTH'; wait_reads 2
docker exec "$N-mock" sh -c 'printf 2 >/tmp/closed; : >/tmp/reads'; wait_reads 5
logged 'Switch: closed' || fail "the closed readings did not arrive"
! logged 'now closed' || fail "two closed readings closed the site"
is "$OPEN" "two closed readings do not close the site"

answer '200|MAINTENANCE '
becomes "$CLOSED" "closes on MAINTENANCE"
failures "$CLOSED" closed
answer '404|'; start; wait_reads 3
is "$CLOSED" "stays closed after a restart without an answer"
pings=$(docker exec "$N-mock" sh -c 'wc -c </tmp/pings')
wait_reads 6
[ "$pings" = "$(docker exec "$N-mock" sh -c 'wc -c </tmp/pings')" ] || fail "heartbeat sent without an open reading"
echo "ok: heartbeat only while the switch says open"

answer '200|authorized'
becomes "$OPEN" "opens on authorized"
answer '200|NOT-AUTHORIZED'
becomes "$CLOSED" "closes on NOT-AUTHORIZED"
answer '200|AUTH'; becomes "$OPEN" "opens again"

docker exec "$N" sh -c 'echo changed >/v/source/agg-main.conf'
becomes "changed default.conf 1" "picks up a changed configuration"
docker exec "$N" sh -c 'echo main >/v/source/agg-main.conf'

if logged secret-address; then fail "the address was logged"; fi
echo "ok: the address is not logged"

start 'http://no-such-host.invalid/x'; sleep 4
is "$OPEN" "stays open after a restart without DNS"
start ''; sleep 3
is "$OPEN" "stays open when the address is not set"
docker exec "$N" sh -c 'rm /v/target/*'; start 'http://no-such-host.invalid/x'
becomes "$OPEN" "opens on a new server without an answer"
echo "all passed"
