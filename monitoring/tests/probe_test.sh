#!/bin/bash
# Runs both probes against the repository's nginx config, with throwaway certificates
# and a stand-in backend and frontend. Needs Docker and openssl; uses no public site.
set -euo pipefail
export MSYS_NO_PATHCONV=1

cd "$(dirname "$0")/../.."
SRC=$(pwd -W 2>/dev/null || pwd)
SITE=giktransport.giki.edu.pk
mkdir -p monitoring/tests/.tmp
TMP=$(mktemp -d "$SRC/monitoring/tests/.tmp/probe.XXXXXX")
NET="giki-probe-test-$$"
cleanup() {
  docker rm -f "$NET-nginx" "$NET-backend" "$NET-blackbox" "$NET-client" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$TMP"
  rmdir monitoring/tests/.tmp 2>/dev/null || true
}
trap cleanup EXIT

certificate() { # directory, host name, days
  mkdir -p "$TMP/$1"
  openssl req -x509 -newkey rsa:2048 -nodes -days "$3" -subj "/CN=$2" -addext "subjectAltName=DNS:$2" \
    -keyout "$TMP/$1/privkey.pem" -out "$TMP/$1/fullchain.pem" 2>/dev/null
  chmod 644 "$TMP/$1"/*
}
certificate good "$SITE" 90
certificate short "$SITE" 3
certificate wrong other.example.test 90
certificate untrusted "$SITE" 90
cat "$TMP"/{good,short,wrong}/fullchain.pem >"$TMP/trusted.pem"
mkdir "$TMP/live" "$TMP/site" "$TMP/site/assets"
page='<!doctype html><div id="root"></div><script type="module" crossorigin src="/assets/index-abc.js"></script>'
reset() {
  cp "$TMP/good/"* "$TMP/live/"
  echo "$page" >"$TMP/site/index.html"
  echo 'console.log(1)' >"$TMP/site/assets/index-abc.js"
  echo ready >"$TMP/backend"
  chmod -R a+rX "$TMP"
}
reset
cat >"$TMP/backend.py" <<'PY'
from http.server import BaseHTTPRequestHandler, HTTPServer
class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        status, kind, body = {
            "ready": (200, "application/json", b'{"status":"ready"}'),
            "down": (503, "application/json", b'{"status":"unavailable"}'),
            "html": (200, "text/html", b"<html>ready</html>"),
        }[open("/t/backend").read().strip()]
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.end_headers()
        self.wfile.write(body)
HTTPServer(("", 8080), Handler).serve_forever()
PY

# No internet access: without its container, the site name would resolve to the real site.
docker network create --internal "$NET" >/dev/null
docker run -d --name "$NET-backend" --network "$NET" --network-alias backend -v "$TMP:/t:ro" python:3.13-alpine python /t/backend.py >/dev/null
docker run -d --name "$NET-nginx" --network "$NET" --network-alias nginx --network-alias "$SITE" \
  --add-host cloud.umami.is:127.0.0.1 --add-host api.github.com:127.0.0.1 \
  -v "$SRC/infrastructure/nginx/nginx.conf:/etc/nginx/conf.d/default.conf:ro" \
  -v "$SRC/infrastructure/nginx/security_headers.conf:/etc/nginx/security_headers.conf:ro" \
  -v "$SRC/infrastructure/nginx/github_contributors.conf:/etc/nginx/github_contributors.conf:ro" \
  -v "$TMP/live:/etc/nginx/certs/transport:ro" -v "$TMP/site:/app/staticfiles:ro" nginx:stable-alpine >/dev/null
image=$(grep -o 'prom/blackbox-exporter:.*' monitoring/docker-compose.yml)
docker run -d --name "$NET-blackbox" --network "$NET" --network-alias blackbox -e SSL_CERT_FILE=/t/trusted.pem -v "$TMP:/t:ro" \
  -v "$SRC/monitoring/blackbox.yml:/etc/blackbox/blackbox.yml:ro" "$image" --config.file=/etc/blackbox/blackbox.yml >/dev/null
docker run -d --name "$NET-client" --network "$NET" -e SSL_CERT_FILE=/t/trusted.pem -e PROBE_ATTEMPTS=1 \
  -v "$TMP:/t:ro" -v "$SRC/monitoring/probe:/probe:ro" python:3.13-alpine sleep 600 >/dev/null

blackbox() { # module, path
  docker exec "$NET-client" wget -qO- "http://blackbox:9115/probe?module=$1&target=https://nginx$2" | awk '$1 == "probe_success" { print $2 }'
}
expect() { # scenario, blackbox frontend, blackbox readiness, text in the outside probe's output
  local out status=0 front ready
  front=$(blackbox frontend /); ready=$(blackbox readiness /api/ready)
  out=$(docker exec -e "PROBE_URL=https://$SITE" "$NET-client" python /probe/probe.py) || status=$?
  if [ "$front $ready" != "$2 $3" ] || ! grep -qF -- "$4" <<<"$out" || { [ "$4" = "readiness: ok" ] && [ "$status" != 0 ]; } ||
    { [ "$4" != "readiness: ok" ] && [ "$status" != 1 ]; }; then
    echo "FAIL: $1: frontend=$front readiness=$ready exit=$status" >&2; echo "$out" >&2
    docker logs "$NET-nginx" 2>&1 | tail -5 >&2
    exit 1
  fi
  echo "ok: $1"
}
use_certificate() { cp "$TMP/$1/"* "$TMP/live/"; docker exec "$NET-nginx" nginx -s reload 2>/dev/null; sleep 1; }

if docker exec "$NET-client" python -c "import socket; socket.create_connection(('1.1.1.1', 443), 3)" 2>/dev/null; then
  echo "FAIL: the test network can reach the internet" >&2; exit 1
fi
for _ in $(seq 20); do [ "$(blackbox readiness /api/ready 2>/dev/null)" = 1 ] && break; sleep 1; done
expect "healthy site passes" 1 1 "readiness: ok"
expiry=$(docker exec "$NET-client" wget -qO- 'http://blackbox:9115/probe?module=frontend&target=https://nginx/' | awk '$1 == "probe_ssl_earliest_cert_expiry" { printf "%d", $2 }')
days=$(((expiry - $(date +%s)) / 86400)); [ "$days" -ge 88 ] && [ "$days" -le 90 ] || { echo "FAIL: certificate has $days days" >&2; exit 1; }
echo "ok: certificate expiry is measured"

echo down >"$TMP/backend"; expect "backend not ready" 1 0 "readiness: FAILED, HTTP 503"
echo html >"$TMP/backend"; expect "readiness answered with a web page" 1 0 "readiness: FAILED, unexpected content type"
reset; rm "$TMP/site/assets/index-abc.js"; expect "app script missing (outside probe only)" 1 1 "frontend: FAILED, HTTP 404"
reset; echo '<h1>Welcome to nginx</h1>' >"$TMP/site/index.html"; expect "wrong page" 0 1 "frontend: FAILED, the page is not the app"
reset; rm "$TMP/site/index.html"; expect "frontend files missing" 0 1 "frontend: FAILED, HTTP"
reset; use_certificate short; expect "certificate close to expiry" 1 1 "certificate: FAILED, certificate expires in 3 days"
use_certificate wrong; expect "certificate for another host" 0 0 "certificate: FAILED, certificate rejected"
use_certificate untrusted; expect "untrusted certificate" 0 0 "certificate: FAILED, certificate rejected"
docker stop -t 1 "$NET-nginx" >/dev/null; expect "server unreachable" 0 0 "certificate: FAILED, cannot connect"
