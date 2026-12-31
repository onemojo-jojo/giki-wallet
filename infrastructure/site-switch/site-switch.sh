#!/bin/sh
# Opens or closes the site from a short text file that its owner edits remotely.
# Runs in the server's `metrics` container. See README.md.
#
# Only a recognised word changes the site. When the file cannot be read, or holds anything
# else, the site stays as it is, so a network problem can never close it.
set -u
umask 022

URL="${SITE_SWITCH_URL:-}"
HEARTBEAT_URL="${SITE_SWITCH_HEARTBEAT_URL:-}"
INTERVAL="${SITE_SWITCH_INTERVAL:-60}"
# Readings in a row that must say "closed". A single one opens the site.
CLOSE_AFTER=3

SOURCE="${SOURCE_DIR:-/source}"
TARGET="${TARGET_DIR:-/target}"
METRICS="${METRICS_DIR:-/metrics}"

log() { echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $*"; }

# Prints open, closed, unreadable or unknown. Never prints the address.
read_switch() {
  [ -n "$URL" ] || { echo unreadable; return; }
  # -f makes error pages count as failures.
  text=$(curl -fsSL --max-time 10 "$URL" 2>/dev/null) || { echo unreadable; return; }
  case "$(printf %s "$text" | tr -d '[:space:]' | tr '[:lower:]' '[:upper:]')" in
    AUTH | AUTHORIZED | OPEN) echo open ;;
    MAINTENANCE | CLOSED | VOID | NOT-AUTHORIZED) echo closed ;;
    *) echo unknown ;;
  esac
}

# Nginx can reload at any time, so it must never see a half-written file.
install_file() {
  cmp -s "$1" "$2" && return 0
  cp "$1" "$2.tmp" && mv -f "$2.tmp" "$2" || log "ERROR: could not write $2"
}

# Runs every time, so that changes to the source files are picked up as well.
apply() {
  if [ "$1" = closed ]; then
    install_file "$SOURCE/status.html" "$TARGET/status.html"
    install_file "$SOURCE/agg-bk.conf" "$TARGET/default.conf"
  else
    install_file "$SOURCE/agg-main.conf" "$TARGET/default.conf"
    rm -f "$TARGET/status.html"
  fi
}

write_metrics() {
  [ -d "$METRICS" ] || return 0
  open=1; [ "$state" = open ] || open=0
  {
    echo "# HELP giki_site_switch_open 1 if the site switch keeps the site open, 0 if it closed it."
    echo "# TYPE giki_site_switch_open gauge"
    echo "giki_site_switch_open $open"
    echo "# HELP giki_site_switch_last_read_timestamp_seconds When the switch last gave a valid answer, or when it started."
    echo "# TYPE giki_site_switch_last_read_timestamp_seconds gauge"
    echo "giki_site_switch_last_read_timestamp_seconds $last_read"
  } >"$METRICS/.giki_site_switch.tmp" && mv -f "$METRICS/.giki_site_switch.tmp" "$METRICS/giki_site_switch.prom" ||
    log "ERROR: could not write the metrics"
}

# The closed page is only there while the site is closed, so it survives a restart as the state.
state=open
[ ! -f "$TARGET/status.html" ] || state=closed
last_read=$(date +%s)
closed_count=0
previous=""
log "Started. The site is $state."
[ -n "$URL" ] || log "ERROR: SITE_SWITCH_URL is not set. The site stays $state."

while true; do
  reading=$(read_switch)
  [ "$reading" = "$previous" ] || log "Switch: $reading"
  previous=$reading

  new=$state
  case "$reading" in
    open) closed_count=0; new=open ;;
    closed)
      closed_count=$((closed_count + 1))
      [ "$closed_count" -lt "$CLOSE_AFTER" ] || new=closed
      ;;
    *) closed_count=0 ;;
  esac
  case "$reading" in open | closed) last_read=$(date +%s) ;; esac

  [ "$new" = "$state" ] || log "The site is now $new."
  state=$new
  apply "$state"
  write_metrics
  if [ "$reading" = open ] && [ -n "$HEARTBEAT_URL" ]; then
    curl -fsS --max-time 10 "$HEARTBEAT_URL" >/dev/null 2>&1 || true
  fi
  sleep "$INTERVAL"
done
