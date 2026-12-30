#!/bin/bash
# Tests giki-backup.sh with real dumps of this repository's schema. Needs Docker; all
# data is made up, and the databases are thrown away.
set -euo pipefail

cd "$(dirname "$0")/.."
TMP=$(mktemp -d)
SOURCE="giki-backup-test-$$"
trap 'docker rm -f -v "$SOURCE" >/dev/null 2>&1 || true; rm -rf "$TMP"' EXIT
export BACKUP_DIR="$TMP/backups" OUTPUT_DIR="$TMP/out" IMAGE=postgres:17-alpine
mkdir "$BACKUP_DIR" "$OUTPUT_DIR"

fail() { echo "FAIL: $*" >&2; cat "$TMP/log" "$OUTPUT_DIR"/*.prom >&2 || true; exit 1; }
run() { bash host/giki-backup.sh "$@" >"$TMP/log" 2>&1; }
says() { grep -q "$1" "$TMP/log" || fail "expected: $1"; }
value() { awk -v m="$1" '$1 == m { print $2 }' "$OUTPUT_DIR"/*.prom; }
sql() { docker exec -i "$SOURCE" psql -X -q -At -v ON_ERROR_STOP=1 -U giki_app -d giki "$@"; }
dump() { docker exec "$SOURCE" pg_dump -U giki_app "$@" | gzip; }
no_leftovers() { [ -z "$(docker ps -aq --filter name=giki-restore-test-)" ] || fail "the throwaway database was not removed"; }

docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull -q "$IMAGE" >/dev/null
docker run -d --name "$SOURCE" --network none -e POSTGRES_USER=giki_app -e POSTGRES_DB=giki -e POSTGRES_HOST_AUTH_METHOD=trust "$IMAGE" >/dev/null
until docker exec "$SOURCE" pg_isready -q -h 127.0.0.1; do sleep 1; done
# Without the goose tool: everything before "Down", in order.
for f in ../backend/sql/schema/*.sql; do
  tr -d '\r' <"$f" | sed '/^-- +goose down/I,$d'
done | sql >/dev/null 2>"$TMP/log"
sql <<'SQL'
CREATE TABLE public.goose_db_version (id int, version_id bigint);
INSERT INTO public.goose_db_version VALUES (1, 26);
CREATE ROLE reader;
GRANT SELECT ON giki_wallet.ledger TO reader;
INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
  SELECT E'Line\nbreak \\. ' || i, i || '@example.test', '0300' || i, 'secret-value', 'STUDENT' FROM generate_series(1, 50) i;
INSERT INTO giki_wallet.wallets (user_id) SELECT id FROM giki_wallet.users;
INSERT INTO giki_wallet.wallets (name, type) VALUES ('system', 'SYS_LIABILITY');
DO $$
DECLARE w uuid; s uuid := (SELECT id FROM giki_wallet.wallets WHERE type = 'SYS_LIABILITY'); t uuid; n int := 0;
BEGIN
  FOR w IN SELECT id FROM giki_wallet.wallets WHERE id <> s LOOP
    n := n + 1;
    INSERT INTO giki_wallet.transactions (type, reference_id) VALUES ('TOPUP', n::text) RETURNING id INTO t;
    INSERT INTO giki_wallet.ledger (wallet_id, amount, balance_after, transaction_id, row_hash) VALUES (s, -100, -100 * n, t, 'h'), (w, 100, 100, t, 'h');
  END LOOP;
END $$;
CREATE DATABASE other;
SQL

# A good backup, with a newer one of another database next to it.
dump giki >"$BACKUP_DIR/a.sql.gz"
dump other >"$BACKUP_DIR/b.sql.gz"
touch -d '3 hours ago' "$BACKUP_DIR/a.sql.gz"
run status || fail "status"
[ "$(value giki_backup_last_success_timestamp_seconds)" = "$(stat -c %Y "$BACKUP_DIR/a.sql.gz")" ] || fail "wrong backup"
[ "$(value giki_backup_size_bytes)" = "$(stat -c %s "$BACKUP_DIR/a.sql.gz")" ] || fail "wrong size"
[ -z "$(value giki_backup_offsite_last_copy_timestamp_seconds)" ] || fail "reported an off-site copy that does not exist"
touch "$OUTPUT_DIR/backup-offsite-copied"; run status
[ -n "$(value giki_backup_offsite_last_copy_timestamp_seconds)" ] || fail "off-site copy not reported"
echo "ok: finds the newest wallet backup"

run restore-test || fail "restore test"
says 'all as in the backup'; says 'The ledger adds up'; no_leftovers
[ "$(value giki_restore_test_ledger_errors)" = 0 ] || fail "ledger errors"
echo "ok: restores a backup and removes the throwaway database"

dump --clean --if-exists --create giki >"$TMP/created.sql.gz"
run restore-test "$TMP/created.sql.gz" || fail "a dump that creates its database"
echo "ok: restores a dump that creates its own database"

# Damaged, interrupted and empty files are newer, but must not count.
good=$(value giki_backup_last_success_timestamp_seconds)
head -c 3000 "$BACKUP_DIR/a.sql.gz" >"$BACKUP_DIR/c.sql.gz"
gzip -dc "$BACKUP_DIR/a.sql.gz" | head -n -40 | gzip >"$BACKUP_DIR/d.sql.gz"
: >"$BACKUP_DIR/e.sql.gz"
run status || fail "status with damaged files"
says 'not usable.*d.sql.gz'
[ "$(value giki_backup_last_success_timestamp_seconds)" = "$good" ] || fail "counted a damaged backup"
if run restore-test "$BACKUP_DIR/d.sql.gz"; then fail "accepted an interrupted backup"; fi
echo "ok: ignores damaged and interrupted backups"

# From here on, a failed test must not renew the time of the last success.
rm "$OUTPUT_DIR/giki_restore_test.prom"
gzip -dc "$BACKUP_DIR/a.sql.gz" | awk '/^COPY giki_wallet.users /{c=1} c && /secret-value/ && !d {d=1; print; print; next} {print}' | gzip >"$TMP/duplicate.sql.gz"
if run restore-test "$TMP/duplicate.sql.gz"; then fail "accepted a backup that breaks a unique key"; fi
says 'cannot be restored'; says 23505; no_leftovers
if grep -qE 'secret-value|example.test' "$TMP/log"; then fail "printed table data"; fi
gzip -dc "$BACKUP_DIR/a.sql.gz" | awk '/^COPY giki_wallet.ledger /{print; c=1; next} c && $0 == "\\." {c=0} !c {print}' | gzip >"$TMP/empty.sql.gz"
if run restore-test "$TMP/empty.sql.gz"; then fail "accepted an empty ledger"; fi
says 'giki_wallet.ledger is missing or empty'
[ ! -e "$OUTPUT_DIR/giki_restore_test.prom" ] || fail "reported a failed test as success"
echo "ok: rejects backups that do not restore, without printing data"

# Money that does not add up is a problem of the database, not of the backup.
sql -c "UPDATE giki_wallet.ledger SET amount = 150 WHERE id = (SELECT id FROM giki_wallet.ledger WHERE amount = 100 LIMIT 1)"
dump giki >"$TMP/ledger.sql.gz"
run restore-test "$TMP/ledger.sql.gz" || fail "ledger mismatch should not fail the restore"
says 'do not add up'
[ "$(value giki_restore_test_ledger_errors)" = 2 ] || fail "expected one transaction and one wallet"
echo "ok: reports a ledger that does not add up"

rm "$BACKUP_DIR"/*; run status || fail "status without backups"
[ -z "$(value giki_backup_last_success_timestamp_seconds)" ] || fail "reported a backup that does not exist"
no_leftovers
echo "all passed"
