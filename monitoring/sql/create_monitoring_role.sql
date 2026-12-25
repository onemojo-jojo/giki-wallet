-- Read-only login for postgres-exporter. Run once as a superuser:
--   psql -X -v ON_ERROR_STOP=1 -f create_monitoring_role.sql
-- then set the password interactively with \password giki_monitor.
-- It is not a migration because roles are cluster-wide and need a secret.
CREATE ROLE giki_monitor LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE CONNECTION LIMIT 5;
GRANT pg_monitor TO giki_monitor;
ALTER ROLE giki_monitor SET default_transaction_read_only = on;
ALTER ROLE giki_monitor SET statement_timeout = '5s';
ALTER ROLE giki_monitor SET lock_timeout = '1s';
