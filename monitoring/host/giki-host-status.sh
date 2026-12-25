#!/bin/bash
# Reports container and deployment state to node-exporter, so that no monitoring
# container needs the Docker socket. Root's cron runs it once a minute (README.md).
#
# It only reads, apart from its own output file, and deploy.sh does not know about it,
# so it cannot affect a deployment. When something cannot be read, the metric is left
# out or the file is not updated, and HostStatusMissing fires.
set -euo pipefail
export LC_ALL=C PATH=/usr/local/bin:/usr/bin:/bin:$PATH
umask 022

DEPLOY_LOG="${DEPLOY_LOG:-/opt_2/giki-wallet-deploy/deploy.log}"
OUTPUT_DIR="${OUTPUT_DIR:-/var/lib/giki-monitoring}"
# Reported as not running even if they do not exist.
REQUIRED="${REQUIRED:-giki_wallet_db giki_wallet_backend giki_wallet_frontend giki_wallet_nginx}"

tmp="$OUTPUT_DIR/.giki_host.tmp"
declare -A seen=()
running="" healthy="" restarts="" logs=""

# Only containers that Docker is told to restart are meant to keep running. That leaves
# out migrations and one-off commands.
ids=$(timeout 20 docker ps -aq --no-trunc)
format='{{.Name}}|{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}|{{.RestartCount}}|{{.HostConfig.RestartPolicy.Name}}|{{.LogPath}}'
# A container can disappear between the two commands, so a partial answer is fine.
# shellcheck disable=SC2086
info=$([ -z "$ids" ] || timeout 20 docker inspect --format "$format" $ids || true)
[ -z "$ids" ] || [ -n "$info" ] || { echo "docker inspect returned nothing" >&2; exit 1; }

while IFS='|' read -r name status health count policy log_path; do
  [ -n "$name" ] && [ -n "$policy" ] && [ "$policy" != no ] || continue
  name=${name#/}
  seen[$name]=1
  label="{container=\"$name\"}"
  running+="giki_container_running$label $([ "$status" = running ] && echo 1 || echo 0)"$'\n'
  restarts+="giki_container_restarts_total$label $count"$'\n'
  if [ "$health" != none ]; then
    healthy+="giki_container_healthy$label $([ "$health" = unhealthy ] && echo 0 || echo 1)"$'\n'
  fi
  if [ -n "$log_path" ] && [ -f "$log_path" ]; then
    # Rotated files have a number after the name.
    bytes=$(stat -c %s "$log_path"* 2>/dev/null | awk '{s += $1} END {printf "%.0f", s}')
    logs+="giki_container_log_bytes$label $bytes"$'\n'
  fi
done <<<"$info"
for name in $REQUIRED; do
  [ -n "${seen[$name]:-}" ] || running+="giki_container_running{container=\"$name\"} 0"$'\n'
done

# Every run of deploy.sh ends with one of these two lines unless it failed or skipped.
last_run="" last_success=""
if [ -f "$DEPLOY_LOG" ]; then
  last_run=$(stat -c %Y "$DEPLOY_LOG")
  line=$(grep -m1 -E '^\[.*\] (No changes|Deploy complete)\.' < <(tac "$DEPLOY_LOG") || true)
  # date cannot read every time zone name, PKT for one. The log uses this server's zone.
  when=$(sed -E 's/^\[([^]]*)\].*/\1/; s/ [A-Z]{3,5} ([0-9]{4})$/ \1/' <<<"$line")
  [ -z "$when" ] || last_success=$(date -d "$when" +%s 2>/dev/null || true)
fi

metric() { # name, type, help, samples
  [ -z "$4" ] || printf '# HELP %s %s\n# TYPE %s %s\n%s\n' "$1" "$3" "$1" "$2" "${4%$'\n'}"
}
{
  metric giki_container_running gauge "1 if the container is running." "$running"
  metric giki_container_healthy gauge "0 if Docker's health check fails. Only for containers that have one." "$healthy"
  metric giki_container_restarts_total counter "Times Docker restarted the container after it exited." "$restarts"
  metric giki_container_log_bytes gauge "Size of the container's log files." "$logs"
  metric giki_deploy_last_run_timestamp_seconds gauge "When deploy.sh last wrote to its log." \
    "${last_run:+giki_deploy_last_run_timestamp_seconds $last_run}"
  metric giki_deploy_last_success_timestamp_seconds gauge "When deploy.sh last finished without an error." \
    "${last_success:+giki_deploy_last_success_timestamp_seconds $last_success}"
  metric giki_host_status_timestamp_seconds gauge "When this file was written." \
    "giki_host_status_timestamp_seconds $(date +%s)"
} >"$tmp"
mv -f "$tmp" "$OUTPUT_DIR/giki_host.prom"
