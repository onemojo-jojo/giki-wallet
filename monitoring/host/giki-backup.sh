#!/bin/bash
# Watches the server's existing daily database backup. It makes no backups itself.
#
#   giki-backup status               report the newest usable backup (cron, hourly)
#   giki-backup restore-test [file]  restore a backup into a throwaway database (cron, monthly)
#
# The restore test never connects to the real database. It starts its own PostgreSQL
# container without a network, and removes it with its data at the end, even after an
# error. It prints table names, row counts and error codes, but no data.
#
# Metrics go to node-exporter. When something cannot be confirmed, the time of the last
# success stays as it was, so the alerts fire. Installation: monitoring/README.md.
set -euo pipefail
export LC_ALL=C PATH=/usr/local/bin:/usr/bin:/bin:$PATH
umask 022

BACKUP_DIR="${BACKUP_DIR:-/opt_2/giki-wallet-deploy/backups}"
OUTPUT_DIR="${OUTPUT_DIR:-/var/lib/giki-monitoring}"
# Whatever copies backups to another place touches this file after it checked the copy.
OFFSITE_STAMP="${OFFSITE_STAMP:-$OUTPUT_DIR/backup-offsite-copied}"
# The major version must match the production database.
IMAGE="${IMAGE:-postgres:17-alpine}"

fail() { echo "ERROR: $*" >&2; exit 1; }

metric() { # name, help, value
  printf '# HELP %s %s\n# TYPE %s gauge\n%s %s\n' "$1" "$2" "$1" "$1" "$3"
}

publish() { # file name; content on stdin
  cat >"$OUTPUT_DIR/.$1.tmp"
  mv -f "$OUTPUT_DIR/.$1.tmp" "$OUTPUT_DIR/$1.prom"
}

# The folder also holds backups of another database, so the content decides.
is_wallet() {
  grep -q '^CREATE SCHEMA giki_wallet;' < <(gzip -dc "$1" 2>/dev/null | head -c 2000000)
}

# pg_dump writes this line last, so an interrupted dump does not have it.
is_complete() {
  local end
  end=$(gzip -dc "$1" 2>/dev/null | tail -n 20) && grep -q '^-- PostgreSQL database dump complete' <<<"$end"
}

newest_backup() {
  local file
  while IFS= read -r file; do
    is_wallet "$file" || continue
    if is_complete "$file"; then
      echo "$file"
      return 0
    fi
    echo "not usable, incomplete or damaged: $file" >&2
  done < <(find "$BACKUP_DIR" -maxdepth 1 -type f -name '*.sql.gz' -printf '%T@ %p\n' | sort -rn | cut -d' ' -f2-)
  return 1
}

status() {
  local file
  [ -r "$BACKUP_DIR" ] || fail "cannot read $BACKUP_DIR"
  file=$(newest_backup) || echo "no usable backup of the wallet database in $BACKUP_DIR" >&2
  {
    if [ -n "$file" ]; then
      metric giki_backup_last_success_timestamp_seconds "When the newest complete wallet backup was written." "$(stat -c %Y "$file")"
      metric giki_backup_size_bytes "Compressed size of that backup." "$(stat -c %s "$file")"
    fi
    if [ -e "$OFFSITE_STAMP" ]; then
      metric giki_backup_offsite_last_copy_timestamp_seconds "When a backup was last copied to another place." "$(stat -c %Y "$OFFSITE_STAMP")"
    fi
    metric giki_backup_status_timestamp_seconds "When this file was written." "$(date +%s)"
  } | publish giki_backup
}

# Lists what the dump contains, one item per line: "rows <table> <count>", "role <name>",
# "database <name>" and "bytes <size>". Table data is only counted.
contents() {
  gzip -dc "$1" | awk '
    { bytes += length($0) + 1 }
    data && $0 == "\\." { print "rows", table, n; data = 0; next }
    data { n++; next }
    /^COPY .* FROM stdin;$/ { table = $2; n = 0; data = 1; next }
    /^ALTER .* OWNER TO [^ ]+;$/ || /^GRANT .* TO [^ ]+;$/ || /^REVOKE .* FROM [^ ]+;$/ { sub(/;$/, "", $NF); print "role", $NF }
    /^ALTER DEFAULT PRIVILEGES FOR ROLE / { print "role", $6 }
    /^\\connect [^ -]/ { print "database", $2 }
    END { printf "bytes %.0f\n", bytes }'
}

restore_test() {
  local file=${1:-} started=$SECONDS list container database root free need role ready="" table count expected actual errors
  if [ -z "$file" ]; then
    file=$(newest_backup) || fail "no usable backup of the wallet database in $BACKUP_DIR"
  fi
  [ -r "$file" ] || fail "cannot read $file"
  is_wallet "$file" && is_complete "$file" || fail "not a complete backup of the wallet database: $file"
  echo "Testing $file"
  list=$(contents "$file")

  # The restored database and its indexes need several times the size of the dump.
  root=$(docker info --format '{{.DockerRootDir}}')
  if free=$(df --output=avail -B1 "$root" 2>/dev/null | tail -n 1); then
    need=$(awk '$1 == "bytes" { printf "%.0f", $2 * 4 + 2e9 }' <<<"$list")
    [ "$free" -gt "$need" ] || fail "not enough free disk space in $root for a safe test"
  fi

  container="giki-restore-test-$$"
  # shellcheck disable=SC2064
  trap "docker rm -f -v $container >/dev/null 2>&1 || true" EXIT
  docker run -d --name "$container" --pull never --network none --memory 1g --cpus 1 \
    -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=restore "$IMAGE" -c fsync=off >/dev/null
  # The image first runs a temporary server, which does not listen on TCP.
  for _ in $(seq 60); do
    if docker exec "$container" pg_isready -q -h 127.0.0.1; then ready=1; break; fi
    sleep 1
  done
  [ -n "$ready" ] || fail "the throwaway database did not start"
  # sqlstate hides messages, because they can quote table data.
  query() { docker exec -i "$container" psql -X -q -At -v ON_ERROR_STOP=1 -v VERBOSITY=sqlstate -U postgres -d "$1"; }

  while read -r role; do
    echo "CREATE ROLE $role;"
  done < <(awk '$1 == "role" && $2 != "postgres" && $2 != "PUBLIC" { print $2 }' <<<"$list" | sort -u) | query restore
  gzip -dc "$file" | query restore >/dev/null || fail "the backup cannot be restored. Codes: https://www.postgresql.org/docs/17/errcodes-appendix.html"
  database=$(awk '$1 == "database" { d = $2 } END { print d ? d : "restore" }' <<<"$list")

  for table in giki_wallet.users giki_wallet.wallets giki_wallet.transactions giki_wallet.ledger public.goose_db_version; do
    awk -v t="$table" '$1 == "rows" && $2 == t && $3 > 0 { ok = 1 } END { exit !ok }' <<<"$list" || fail "$table is missing or empty in the backup"
  done
  expected=$(awk '$1 == "rows" { print $2 "|" $3 }' <<<"$list")
  actual=$(while IFS='|' read -r table count; do echo "SELECT '$table', count(*) FROM $table;"; done <<<"$expected" | query "$database")
  if [ "$actual" != "$expected" ]; then
    diff <(echo "$expected") <(echo "$actual") >&2 || true
    fail "row counts differ from the backup file (< backup, > restored)"
  fi
  echo "Restored $(wc -l <<<"$expected") tables with $(awk -F'|' '{ n += $2 } END { print n }' <<<"$expected") rows, all as in the backup"

  # Every transaction moves money between wallets, so its entries add up to zero. A
  # wallet's latest balance is the sum of its entries.
  errors=$(query "$database" <<'SQL'
SELECT (SELECT count(*) FROM (SELECT FROM giki_wallet.ledger GROUP BY transaction_id HAVING sum(amount) <> 0) t)
     + (SELECT count(*) FROM (SELECT FROM giki_wallet.ledger GROUP BY wallet_id
                              HAVING sum(amount) <> (array_agg(balance_after ORDER BY created_at DESC, id DESC))[1]) w);
SQL
  )
  {
    metric giki_restore_test_last_success_timestamp_seconds "When a backup was last restored completely." "$(date +%s)"
    metric giki_restore_test_ledger_errors "Transactions and wallets in that backup whose ledger entries do not add up." "$errors"
  } | publish giki_restore_test
  if [ "$errors" != 0 ]; then
    echo "WARNING: the restore worked, but $errors transactions or wallets do not add up. The database itself has this problem." >&2
  else
    echo "The ledger adds up"
  fi
  echo "Restore test passed in $((SECONDS - started)) s"
}

case "${1:-}" in
  status) status ;;
  restore-test) restore_test "${2:-}" ;;
  *) echo "usage: giki-backup status | restore-test [file]" >&2; exit 2 ;;
esac
