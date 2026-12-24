# Alert runbooks

Thresholds are starting points until they are measured against production traffic. Prometheus is at `127.0.0.1:9090` and Alertmanager at `127.0.0.1:9093` on the server, through an SSH tunnel only. Never paste customer data, payment references or secrets into Discord.

**Owners.** Each alert names a role. Fill in the people in a private document, not here.

**Escalation.** Acknowledge a critical alert in the channel. If nobody has within 15 minutes, call the backup contact.

**Silencing.** Use Alertmanager's *New silence*, matching one `alertname`, with an end time and a reason. Never silence `Watchdog`: the external monitor would report an outage.

## BackendDown

**Owner:** Backend

The backend is stopped, restarting, or too overloaded to answer.

1. `docker ps -a --filter name=giki_wallet_backend`: is it running, restarting or missing?
2. `docker logs --tail 100 giki_wallet_backend`: a missing environment variable stops it at startup.
3. `tail -50 deploy.log` in the deployment folder: did a deployment just fail?

**Recovered when:** `up{job="giki-backend"}` is 1 and a normal page loads.

**Possible false alarm:** A deployment that takes over two minutes. Prometheus attached to the wrong `APP_NETWORK`.

## BackendHighErrorRate

**Owner:** Backend

At least 10 server errors and over 10% of requests failing in five minutes. Top-ups refused while the JazzCash outage banner is on are not counted.

1. Prometheus: `route:giki_backend_http_5xx:increase5m` shows which routes fail.
2. Check whether a database alert is firing as well. If so, start there.
3. Read backend logs for that time.

**Recovered when:** The ratio stays under 10% for five minutes.

**Possible false alarm:** A single client repeatedly calling one broken page.

## BackendPanics

**Owner:** Backend

A request crashed inside its handler. The backend recovered and kept running. This is always a bug, never a rejected request.

1. `docker logs --since 20m giki_wallet_backend 2>&1 | grep -A 30 'PANIC RECOVERED'` shows the route and the stack trace. Do not paste it into Discord: paths can contain payment references.
2. If the route is a payment or booking route, check that the affected request did not leave a payment, ticket or balance half done.
3. If it started after a deployment, `giki_backend_build_info` shows which commit is running. Consider rolling back.
4. Open an issue with the stack trace, without customer data.

**Recovered when:** 15 minutes pass without another panic. The bug remains until it is fixed.

**Possible false alarm:** None known. A panic outside a request stops the backend and raises BackendDown instead if it stays down.

## FrontendUnavailable

**Owner:** Server

Nginx has not served the app page with a valid certificate for three minutes. The probe runs inside the server, so students may see a different error.

1. Open the site from a phone on mobile data.
2. `docker ps -a --filter name=giki_wallet_nginx` and `docker logs --tail 100 giki_wallet_nginx`.
3. If the browser reports a certificate problem, check the files in `certs/transport` and their dates.
4. If nginx serves the wrong page or a 404, check `docker logs giki_wallet_frontend`: it copies the built files at startup.

**Recovered when:** `probe_success{check="frontend"}` is 1 and the site opens from outside.

**Possible false alarm:** A deployment that takes over three minutes.

## BackendNotReady

**Owner:** Backend

`/api/ready` has failed for two minutes. It fails when the backend is stopped or cannot get a working database connection within 1.5 seconds.

1. Check for a database alert and start there if one is firing.
2. `docker logs --tail 100 giki_wallet_backend` and look for `READINESS: database check failed`, which gives the reason.
3. No such line means requests are not reaching the backend: check that it is running, then nginx.
4. Restarting the backend does not fix a database outage.

**Recovered when:** `/api/ready` returns `{"status":"ready"}`.

**Possible false alarm:** A backend version from before `/ready` existed, which answers 404.

## TLSCertificateExpiring

**Owner:** Server

The certificate that nginx serves expires in under 21 days.

1. Ask whoever issues the certificate for a renewal.
2. Install it in `certs/transport` and reload nginx: `docker exec giki_wallet_nginx nginx -s reload`.

**Recovered when:** The new expiry date is over 21 days away.

**Possible false alarm:** None known.

## TLSCertificateExpiryCritical

**Owner:** Server

The certificate expires in under 7 days. Once it does, browsers refuse the site and payment callbacks may fail.

1. Follow the steps for TLSCertificateExpiring today, and tell the hosting owner.

**Recovered when:** The new expiry date is over 21 days away.

**Possible false alarm:** A replaced certificate that nginx has not reloaded yet.

## BookingServerErrors

**Owner:** Backend

Hold, confirm or cancel requests return 5xx. Full trips and validation errors are 4xx and are not counted.

1. Look at the pool and PostgreSQL alerts first: connection waits were part of the November incident.
2. Read backend logs for the affected route.

**Recovered when:** No new 5xx for five minutes.

**Possible false alarm:** Three unrelated errors in five minutes.

## DatabasePoolExhausted

**Owner:** Backend

Every backend database connection is in use, so requests wait or time out.

1. On the database: `SELECT pid, state, wait_event_type, now() - xact_start AS age, left(query, 80) FROM pg_stat_activity WHERE datname = current_database() ORDER BY age DESC NULLS LAST;`
2. Many rows idle in transaction or waiting on locks point to blocked transactions, not to a small pool.
3. Do not raise the pool size as the fix. See issue 132.

**Recovered when:** Acquired connections drop below the maximum and bookings succeed.

**Possible false alarm:** None known. Short bursts under a minute do not fire.

## DatabaseConnectionPressure

**Owner:** Backend

Over 80% of the pool has been in use for two minutes.

1. Follow the steps for DatabasePoolExhausted.

**Recovered when:** Usage stays under 80%.

**Possible false alarm:** A busy booking window that the pool is handling. Tune against real traffic.

## DatabasePoolWaiting

**Owner:** Backend

Successful connection requests took over 250 ms on average in five minutes. This is not a count of waiting requests, and requests that gave up are excluded.

1. Follow the steps for DatabasePoolExhausted.

**Recovered when:** The average falls below 250 ms.

**Possible false alarm:** A cold start that opens many connections at once.

## DatabaseAcquireCanceled

**Owner:** Backend

Requests stopped waiting for a connection because they timed out or the client left.

1. Follow the steps for DatabasePoolExhausted.

**Recovered when:** The counter stops rising.

**Possible false alarm:** Many users closing the page during a slow moment.

## PostgreSQLDown

**Owner:** Database

The exporter cannot connect. The database may be down, full, or rejecting the monitoring login.

1. `docker ps -a --filter name=giki_wallet_db` and `docker logs --tail 100 giki_wallet_db`.
2. If the app still works, check the `giki_monitor` login and its password file.
3. Check free disk space.

**Recovered when:** `pg_up` is 1.

**Possible false alarm:** A changed monitoring password, or `giki_monitor` at its connection limit.

## PostgreSQLConnectionPressure

**Owner:** Database

Over 80% of `max_connections` is used, counting idle connections.

1. `SELECT usename, application_name, state, count(*) FROM pg_stat_activity GROUP BY 1, 2, 3 ORDER BY 4 DESC;`
2. Look for extra backend copies, admin tools or scripts.

**Recovered when:** Usage stays under 80%.

**Possible false alarm:** Old and new backends overlapping.

## HostDiskSpaceLow

**Owner:** Server

A disk has under 15% free.

1. `df -h` and `docker system df`.
2. Remove unused images and old logs. Never delete Docker volumes or PostgreSQL files.

**Recovered when:** Free space is over 15%.

**Possible false alarm:** A very large disk, where 15% is still plenty.

## HostDiskSpaceCritical

**Owner:** Server

A disk has under 5% free. PostgreSQL stops accepting writes when it is full.

1. Follow the steps for HostDiskSpaceLow now, and tell the database owner.

**Recovered when:** Free space is over 5%, then over 15%.

**Possible false alarm:** None known.

## HostMemoryLow

**Owner:** Server

Under 10% of memory has been available for five minutes.

1. `free -h` and `docker stats --no-stream`.
2. `dmesg -T | grep -i oom`: has the kernel already killed something?

**Recovered when:** Available memory is over 10%.

**Possible false alarm:** Backups or image pulls.

## ScrapeTargetDown

**Owner:** Server

An exporter, Prometheus or Alertmanager cannot be read, so its alerts cannot fire.

1. `docker compose ps -a` and `docker compose logs --tail 50` in the monitoring folder.

**Recovered when:** `up` is 1 for every target.

**Possible false alarm:** Monitoring maintenance.

## MetricsMissing

**Owner:** Backend

A target responds but a metric that alerts need is gone, often after an upgrade or rename.

1. Compare the target's `/metrics` with the names in `alerts.yml`.
2. For PostgreSQL, check that `giki_monitor` still has `pg_monitor`.

**Recovered when:** The metric is back, or the rule is updated.

**Possible false alarm:** A server disk using a file system other than ext, XFS or Btrfs.

## RuleEvaluationFailing

**Owner:** Server

Prometheus fails to evaluate at least one rule.

1. Prometheus `/rules` shows the error.
2. Run `promtool check rules` on the installed file.

**Recovered when:** No errors on `/rules`.

**Possible false alarm:** None known.

## DiscordDeliveryFailing

**Owner:** Server

Alertmanager could not deliver to Discord in the last 15 minutes. The heartbeat is paused at the same time, so the external monitor also reports this.

1. `docker compose logs --tail 50 alertmanager`.
2. Check Discord's status page, then whether the webhook was deleted. Replace it if so (README, "Change a webhook").
3. Read Alertmanager `/#/alerts` for anything you missed.

**Recovered when:** A test alert arrives. The heartbeat resumes 15 minutes after the last failure.

**Possible false alarm:** Discord being briefly unavailable.

## Watchdog

**Owner:** Server

This always fires and goes only to the external monitor. **You act when the external monitor says the heartbeat stopped.**

1. Does the site load? If not, treat it as a server outage and contact the hosting owner.
2. If it does, run `docker compose ps -a` in the monitoring folder. Prometheus or Alertmanager may be down.
3. If both are running, check DiscordDeliveryFailing.

**Recovered when:** The external monitor reports recovery.

**Possible false alarm:** A network fault between the server and the external monitor.

## Outside check

**Owner:** Server

Posted by the hosted uptime monitor or by the *Outside site check* GitHub workflow, not by Alertmanager.

1. Open the site from a phone on mobile data. If it loads, wait for the next check.
2. `certificate: cannot connect` with no other alert means the server, its network or DNS is unreachable from outside. Contact the hosting owner.
3. `frontend: HTTP 404` means the page refers to an app file that does not exist, usually after a partial deployment. Check `deploy.log`.
4. `readiness` failures: follow BackendNotReady.

**Recovered when:** The check posts that it is resolved.

**Possible false alarm:** A network fault between GitHub and the server.
