# Monitoring

A separate Compose project that alerts a private Discord channel. `deploy.sh` does not manage it, and stopping it does not affect the application.

```
backend, postgres-exporter, node-exporter, blackbox-exporter (site, readiness, TLS)
                                  ^-- giki-host-status, from cron (containers, deployments)
        | scraped every 15 s
    Prometheus --alerts--> Alertmanager --> Discord
                                  |
                                  +-- ping every minute --> external heartbeat monitor --> email or phone
```

The external monitor runs outside the server and alerts when pings stop. That covers a dead server, Prometheus or Alertmanager. Pings also stop when Discord delivery fails, because Discord cannot report that itself.

The site is checked from three places:

| Check | Runs | Detects | Reports within |
|---|---|---|---|
| Hosted uptime monitor (**main outside check**) | Outside | Server, network, DNS, TLS, page and readiness failures | About 5 minutes, depending on the service |
| `blackbox-exporter` | On the server, through nginx | Page, readiness and certificate expiry | 3 to 5 minutes, in Discord |
| *Outside site check* workflow (backup) | GitHub | As the hosted monitor, plus a missing app file | 15 minutes or more. GitHub can delay or skip runs |

| File | Purpose |
|---|---|
| `alerts.yml` | Alert rules |
| `blackbox.yml` | What counts as a working page and a ready backend |
| `probe/probe.py` | The outside check that GitHub runs |
| `alertmanager.yml` | Grouping, repeats, inhibition and receivers |
| `RUNBOOKS.md` | What to do for each alert |
| `host/giki-host-status.sh` | Reports container and deployment state to node-exporter |
| `host/giki-backup.sh` | Checks the daily database backup, and tests whether it can be restored |
| `grafana/` | Dashboards and their data source |
| `sql/create_monitoring_role.sql` | Read-only database login for the exporter |
| `tests/` | Rule tests and a delivery test against a mock Discord |

## Install

An authorized operator does this on the server. Merging to `main` does **not** install or update it.

1. **Copy this folder** to its own directory, such as `/opt_2/giki-wallet-monitoring`, not inside the deployment folder.
2. **Remove the old copies.** If the production Compose file has `prometheus`, `postgres-exporter` or `node-exporter`, run `docker compose rm -sf prometheus postgres-exporter node-exporter` there and delete those three services from it. The old `prometheus_data` volume keeps past metrics until you remove it.
3. **Create the database login** with `sql/create_monitoring_role.sql`, then set a new random password with `\password giki_monitor`. `pg_stat_statements` is not needed.
4. **Create a Discord webhook** in a private channel.
5. **Create the heartbeat check** at a hosted service that alerts when pings stop and accepts `POST` (Healthchecks.io, for example). Use a period of 1 minute and a grace time of 5 minutes. Have it notify by email or phone, not only Discord.
6. **Write the secrets.** Type each value at the prompt so that it stays out of the shell history:

   ```bash
   sudo install -d -m 700 secrets
   for name in discord_webhook_url heartbeat_url postgres_password grafana_password; do
     read -rsp "$name: " value; echo
     printf %s "$value" | sudo install -m 400 -o 65534 -g 65534 /dev/stdin "secrets/$name"
   done; unset value
   ```

   The containers run as uid 65534, so the files must belong to it.
7. **Set `.env`** from `.env.example`.
8. **Check that the backend has `/ready`:** `curl -s 127.0.0.1:8080/ready` returns `{"status":"ready"}`. Older versions answer 404 and would raise BackendNotReady.
9. **Install the host status script** as described below.
10. **Start:** `docker compose up -d`

### Host status script

It reads container states, log sizes and `deploy.log` once a minute, so that no monitoring container needs access to Docker. It changes nothing except its own file in `/var/lib/giki-monitoring`, and `deploy.sh` does not depend on it. It runs as root, so install it as a copy that only root can change:

```bash
sudo install -d -m 755 /var/lib/giki-monitoring
sudo install -m 755 -o root -g root host/giki-host-status.sh /usr/local/sbin/giki-host-status
sudo /usr/local/sbin/giki-host-status && cat /var/lib/giki-monitoring/giki_host.prom
echo '* * * * * root timeout 50 /usr/local/sbin/giki-host-status 2>&1 | logger -t giki-host-status' | sudo tee /etc/cron.d/giki-host-status
```

The file must contain `giki_deploy_last_success_timestamp_seconds`. If it does not, `deploy.sh` on the server words its log differently from the one in this repository. If the deployment folder is not `/opt_2/giki-wallet-deploy`, write `timeout 50 env DEPLOY_LOG=<folder>/deploy.log /usr/local/sbin/giki-host-status` in the cron line.

When you add this to an installation that already runs, do it before you update the rules. Then run `docker compose up -d --force-recreate prometheus alertmanager node-exporter`.

### Backup check and restore test

The server already makes a daily backup. `giki-backup` only watches it, and adds no second one:

- `status` looks for the newest `*.sql.gz` file that is complete and contains the wallet database. File names do not matter.
- `restore-test` restores that file into its own PostgreSQL container, which has no network and limited memory and CPU. It checks the row count of every table and that the ledger adds up, then removes the container and its data. It never connects to the real database.

```bash
sudo install -m 755 -o root -g root host/giki-backup.sh /usr/local/sbin/giki-backup
sudo /usr/local/sbin/giki-backup status && cat /var/lib/giki-monitoring/giki_backup.prom
sudo /usr/local/sbin/giki-backup restore-test
sudo tee /etc/cron.d/giki-backup <<'CRON'
30 * * * * root timeout 600 /usr/local/sbin/giki-backup status 2>&1 | logger -t giki-backup
0 22 1 * * root timeout 3600 nice -n 19 /usr/local/sbin/giki-backup restore-test 2>&1 | logger -t giki-backup
CRON
```

Run the first restore test by hand in a quiet hour. If it fails with an error code, the backup script uses an option that the test does not know, or the backup is broken. Find out which before you rely on it.

The backups contain personal and financial data, so only root and the account that makes them should be able to read them. That account must keep owning the folder, or the daily backup fails:

1. Find the account whose `crontab -l` lists the backup job, and check that it owns the folder: `stat -c '%U %A' /opt_2/giki-wallet-deploy/backups`.
2. Make sure that no other account needs the folder.
3. `sudo chmod 700 /opt_2/giki-wallet-deploy/backups`
4. After the next daily backup, `sudo /usr/local/sbin/giki-backup status` must still find a new file.

### Off-site copies

Until a copy outside the server is confirmed, `BackupOffsiteMissing` fires, because losing the server would mean losing the data. Choose a place that the hosting owner approves:

- Encrypt each file before it leaves the server, with a public key such as `age` or `gpg` uses. Keep the private key somewhere else, and make sure that two people can reach it.
- Use a login that can add files but not delete or change old ones.
- After the copy, compare its size or checksum with the original. Only then run `touch /var/lib/giki-monitoring/backup-offsite-copied`.

### Log limits

The repository's `docker-compose.yml` limits each container log to 250 MB. The server has its own copy, so add the `x-logging` block and the `logging: *logging` lines there by hand, and check the file with `docker compose config --quiet`.

- `backend`, `frontend`, `migrations` and `nginx` pick the limit up at the next deployment. Recreating a container deletes its old log.
- `db` picks it up only when it is recreated, which stops the application for some seconds. Do that in a quiet period with `docker compose up -d --no-deps db`. The data is in a volume and is kept.

### Outside checks

1. **Hosted uptime monitor.** Create two HTTPS checks at a service that runs outside the campus network, every 1 to 5 minutes, using `GET`. Have both alert by email or phone as well as Discord, after two failures in a row.

   | URL | Must return |
   |---|---|
   | `https://<site>/` | 200, containing `<div id="root">` |
   | `https://<site>/api/ready` | 200, containing `"status":"ready"` |

   Turn on certificate expiry alerts, at 21 days if it can be set.
2. **GitHub backup check.** It is off until you set the repository variable `PROBE_URL` to `https://<site>`. Add the webhook as the repository secret `DISCORD_WEBHOOK_URL`, then run *Outside site check* once by hand. It posts when the result changes, and tries again on the next run if Discord did not accept the message. Its logs are public and contain only pass or fail reasons. GitHub turns the schedule off after 60 days without repository activity.

### Dashboards

Grafana shows the same numbers that the alerts use, for finding causes. It sends no alerts, and nobody needs to watch it. Only the server itself can reach it, so open it through an SSH tunnel:

```bash
ssh -L 3001:127.0.0.1:3001 <user>@<server>
```

Then open `http://localhost:3001` and sign in as `admin` with the password from `secrets/grafana_password`.

To add it to an installation that already runs, write the secret, then start it:

```bash
read -rsp "Grafana password: " value; echo
printf %s "$value" | sudo install -m 400 -o 65534 -g 65534 /dev/stdin secrets/grafana_password; unset value
docker compose up -d grafana
```

The dashboards are files and cannot be changed in the browser. To change one, copy it in Grafana, edit the copy, export its JSON to `grafana/dashboards/` and open a pull request. A restart removes copies that were not exported. After an update of those files, run `docker compose restart grafana`.

## Verify

- Every target is up at `127.0.0.1:9090/targets`, through an SSH tunnel.
- Send a test alert. It arrives in about 10 seconds, and its recovery about two minutes later:

  ```bash
  docker compose exec alertmanager amtool --alertmanager.url=http://127.0.0.1:9093 alert add InstallTest severity=critical component=monitoring \
    --annotation='summary="Installation test"' --annotation='description="Ignore"' --end="$(date -u -d '+1 minute' +%Y-%m-%dT%H:%M:%SZ)"
  ```

- `docker compose stop prometheus`, wait for the external monitor to notify you (about 10 minutes), then start it. Repeat with `alertmanager`.
- `probe_success` is 1 for both checks at `127.0.0.1:9090/graph`, and the certificate expiry date is right: `probe_ssl_earliest_cert_expiry`.
- From outside the server, ports 3001, 9090, 9093 and 9115 must refuse connections.

## Operate

- **Apply changes:** copy the files, then `docker compose up -d --force-recreate prometheus alertmanager blackbox-exporter`. If `host/giki-host-status.sh` changed, install it again.
- **Change a webhook:** write the secret file again as in step 6, then `docker compose up -d --force-recreate alertmanager`. Delete the old webhook in Discord.
- **Turn off:** `docker compose down`. Pause the heartbeat check first. To stop the GitHub check, delete `PROBE_URL`. Add `-v` only to delete stored metrics and silences.
- **Readiness:** `/ready` tests only the database. Docker and `deploy.sh` must keep using `/health`, because restarting the backend does not fix a database outage.
- **Application network:** Prometheus and two exporters join it, so `docker compose down` in the deployment folder cannot remove the network while monitoring runs. `deploy.sh` never does this.

## Backend metrics

The backend serves these at `/metrics`, which nginx does not publish. Labels come from fixed sets: the HTTP method (`other` if unknown), the route template and the status code.

| Metric | Meaning |
|---|---|
| `giki_backend_http_requests_total` | Requests by method, route and status. 500, 502, 503 and 504 start at zero for every route |
| `giki_backend_http_request_duration_seconds` | Request duration, with the same labels and buckets up to 120 s |
| `giki_backend_http_requests_in_flight` | Requests being handled now |
| `giki_backend_panics_recovered_total` | Handler crashes that were recovered |
| `giki_backend_build_info` | Commit (`revision`) and Go version of the running build |
| `giki_backend_db_pool_*` | Connection pool state, waits and cancellations |
| `giki_payment_gateway_requests_total` | JazzCash operations (`mwallet`, `inquiry`, `card_callback`) by result, from a fixed list |
| `giki_payment_gateway_request_duration_seconds` | How long JazzCash took to answer |
| `giki_payment_topups_last_hour` | Top-ups started in the last hour, by method and status |
| `giki_payment_last_success_timestamp_seconds`, `giki_payment_users_since_last_success` | When a top-up last worked, and how many students have tried since |
| `giki_payment_pending`, `giki_payment_polling_locks_abandoned` | Top-ups without a result |
| `giki_payment_failed_last_day` | Top-ups of the last 24 hours stored as failed, by reason. `unverified` means that no JazzCash code confirms the failure |
| `giki_payment_rechecks_total` | Background status checks of unfinished top-ups, by result |
| `giki_payment_uncredited`, `giki_payment_credited_not_success` | Payments and wallet deposits that disagree |
| `giki_booking_operations_total` | Hold, confirm, cancel and release requests by result, from a fixed list |
| `giki_booking_operation_duration_seconds` | How long booking requests took |
| `giki_booking_in_progress`, `giki_booking_slow_in_progress` | Booking requests running now, and those running for over 15 seconds |
| `giki_booking_expired_holds`, `giki_booking_expired_hold_oldest_seconds` | Expired holds that still block seats |
| `giki_booking_seat_mismatch_trips` | Upcoming trips whose free seats do not add up |
| `giki_jobs_due`, `giki_jobs_oldest_due_seconds` | Emails and payment rechecks that no worker has started, by type |
| `giki_jobs_retrying`, `giki_jobs_finished_last_15m` | Jobs waiting for another try, and jobs that completed or failed for good |
| `giki_jobs_processing` | Started jobs by time since their last update. Over 15 minutes means stuck |
| `giki_scheduled_task_overdue_seconds` | How long the oldest item that a scheduled task should have handled has waited, by task |
| `giki_security_events_total` | Sign-ins, failed security checks and admin changes, by action and status |
| `giki_security_event_write_failures_total` | Security events missing from the security log. `canceled` means that the caller hung up first |
| `go_*`, `process_*` | Go runtime, memory, open files and start time |

The `giki_payment_*` metrics other than `gateway` come from read-only queries. The backend runs them once a minute on a separate connection with a 5 second limit. The seat, hold and job metrics work the same way.

Payment metrics show our own records: a payment that is not SUCCESS here may still have been charged. Only JazzCash's settlement report can prove otherwise.

Booking results that mean a system fault are `gave_up` (the student left after waiting 15 seconds or more), `dependency_error`, `pool_timeout`, `db_error` and `internal`. All other results are ordinary rejections and do not count as failures. `classifyBooking` in `backend/internal/transport/booking_metrics.go` decides, and counts any error code it does not know as `internal`.

Scheduled tasks are watched through the work they leave behind, so a stopped task shows only once something is due. `overdueTaskSQL` in `backend/internal/worker/schedule_metrics.go` repeats the conditions of those tasks. Change them together.

New metrics must not use labels taken from users, payments, raw paths or gateway messages.

## Backend logs

One JSON object per line, with `time`, `level` and `msg`. A line that belongs to a web request has its `request_id`, and a line from a background task has `source`. The API returns the same ID in the `X-Request-ID` header and in `meta.request_id`, and nginx writes it to its access log.

```bash
docker logs --since 1h giki_wallet_backend 2>&1 | grep '"level":"ERROR"'
docker logs --since 1h giki_wallet_backend 2>&1 | grep '<request ID>'
```

- **One line per request** with the method, route, status and duration. It has no path, query, address or body. Successful `/health`, `/ready` and `/metrics` requests are not logged.
- **Masked in every line:** email addresses, phone numbers, CNICs and other numbers of ten or more digits, tokens, passwords and query strings. Names and free text are not recognised, so do not log them.
- **Payment references** are shortened to `T..` and their last four characters. Together with the time, that finds the payment in the admin panel.
- **Retention** is by size, see *Log limits*. Recreating the container, which a deployment can do, deletes its log.
- **Nginx** would write password reset and email verification links to its access log. `infrastructure/nginx/nginx.conf` leaves out the query, but the server has its own copy: add its `map` and `log_format` there and name the format in every `access_log` line.

## Host metrics

`giki-host-status` and `giki-backup` write these, and node-exporter publishes them. Containers that Docker is not told to restart, such as `migrations`, are left out.

| Metric | Meaning |
|---|---|
| `giki_container_running`, `giki_container_healthy` | Container state and health check result, 1 or 0 |
| `giki_container_restarts_total` | Restarts after the container exited by itself. Starts again at 0 when it is recreated |
| `giki_container_log_bytes` | Size of the container's log files |
| `giki_deploy_last_run_timestamp_seconds`, `giki_deploy_last_success_timestamp_seconds` | When `deploy.sh` last wrote to its log, and last finished without an error |
| `giki_host_status_timestamp_seconds` | When the report was written |
| `giki_backup_last_success_timestamp_seconds`, `giki_backup_size_bytes` | Age and size of the newest complete wallet backup |
| `giki_backup_offsite_last_copy_timestamp_seconds` | When a copy outside the server was last confirmed |
| `giki_backup_status_timestamp_seconds` | When backups were last checked |
| `giki_restore_test_last_success_timestamp_seconds`, `giki_restore_test_ledger_errors` | The last successful restore test, and ledger mismatches in it |

## Test

```bash
docker run --rm -v "$PWD/monitoring:/m:ro" --entrypoint promtool prom/prometheus:v3.15.1 test rules /m/tests/alerts_test.yml
monitoring/tests/delivery_test.sh
monitoring/tests/probe_test.sh
python3 monitoring/tests/probe_message_test.py
monitoring/tests/host_status_test.sh
monitoring/tests/backup_test.sh
monitoring/tests/dashboards_test.sh
```

## Browser reports

Browsers send a report to `/api/frontend/status` when the app starts, a page crashes, or the app's own code fails. A report holds a fixed word and the app's commit, and nothing else: no error text, page address, user or cookie. The backend counts reports and does not log or store them.

| Metric | Labels |
|---|---|
| `giki_frontend_events_total` | `kind`: `started`, `load_failed`, `crash`, `script_error` or `unhandled_rejection`. `version`: `same` or `different` compared to the backend, or `unknown` |

A browser sends each kind once per page load. The address is public, so anybody can send false reports. They cannot create new series, and the backend accepts at most 50 per second, with bursts of 500.
