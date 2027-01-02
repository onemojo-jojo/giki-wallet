# Alert runbooks

Thresholds are starting points until they are measured against production traffic. Prometheus is at `127.0.0.1:9090` and Alertmanager at `127.0.0.1:9093` on the server, through an SSH tunnel only. Never paste customer data, payment references or secrets into Discord.

**Owners.** Each alert names a role. Fill in the people in a private document, not here.

**Escalation.** Acknowledge a critical alert in the channel. If nobody has within 15 minutes, call the backup contact.

**Silencing.** Use Alertmanager's *New silence*, matching one `alertname`, with an end time and a reason. Never silence `Watchdog`: the external monitor would report an outage.

**Planned closures.** Closing the site with the site switch sends [SiteClosed](#siteclosed) and holds back the alerts that the closure would cause. No silence is needed. The checks from outside the server still report the closure.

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

1. `docker logs --since 20m giki_wallet_backend 2>&1 | grep 'PANIC RECOVERED' | tail -1 | sed 's/\\n/\n/g; s/\\t/  /g'` shows the route and the stack trace. Do not paste it into Discord.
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
4. If the site shows the closed page, see [SiteClosed](#siteclosed). `docker exec giki_wallet_nginx grep -c default_server /etc/nginx/conf.d/default.conf` prints more than 0 while the site switch has it closed.
5. If nginx serves another wrong page or a 404, check `docker logs giki_wallet_frontend`: it copies the built files at startup.

**Recovered when:** `probe_success{check="frontend"}` is 1 and the site opens from outside.

**Possible false alarm:** A deployment that takes over three minutes.

## SiteClosed

**Owner:** Server

The site switch read a closing word three times in a row. A failed download cannot cause this.

1. Ask the owner of the switch whether the closure is planned. If it is, there is nothing to do.
2. If it is not, somebody else may have changed the switch file. The owner sets it back to `AUTH`, then checks who has access to the account.
3. `docker logs --tail 50 giki_wallet_metrics` shows when the site was closed and opened.

**Recovered when:** The site has been open for five minutes. It opens one to seven minutes after the file says `AUTH`, because GitHub, the switch and nginx each add a delay.

**Possible false alarm:** None known.

## SiteSwitchUnreadable

**Owner:** Server

The site keeps running as it was, so this is not an outage. Only the remote control is missing.

1. `docker logs --tail 50 giki_wallet_metrics`: `unreadable` means that the download fails, and `unknown` that the file holds a word the switch does not know.
2. `unknown`: the owner corrects the word. The accepted ones are in `infrastructure/site-switch/README.md`.
3. `unreadable`: check the server's network and DNS, and that `SITE_SWITCH_URL` is set. Do not post the address.
4. No recent log lines: check that the `giki_wallet_metrics` container runs and mounts `/var/lib/giki-monitoring` as `/metrics`.

**Recovered when:** The switch gives a valid answer again.

**Possible false alarm:** A long GitHub outage.

## FrontendBroken

**Owner:** Frontend

Browsers report `crash` when the crash page replaced a page, and `load_failed` when the app's code did not load, which leaves a blank page.

1. Open the site in a private window, on a phone and a computer. Try sign-in, booking and top-up up to the last step.
2. In Prometheus, `sum by (kind) (increase(giki_frontend_events_total[10m]))` shows which of the two it is.
3. `load_failed`: open the browser's network panel. If a file under `/assets/` is missing or returns HTML, the frontend was copied only partly: `docker logs giki_wallet_frontend`, then recreate that container.
4. `crash`: the browser console shows the error. If it began with a deployment, go back to the previous frontend image.
5. Someone may have paid or booked just before the crash. Check their wallet and tickets before you tell them to try again.

**Recovered when:** Less than 20% of page loads fail.

**Possible false alarm:** Anybody can send false events to the public address. If the site works on several devices and nobody complains, look for many `POST /api/frontend/status` requests from one address in the Nginx log.

## FrontendCrashes

**Owner:** Frontend

Fewer pages are affected than in [FrontendBroken](#frontendbroken). Reports do not say which page, because they contain no addresses.

1. Ask in support channels which page and device people were using.
2. Try the pages that changed in the last deployment, with real cases such as an empty ticket list or a cancelled trip.
3. The browser console shows the error. Fix it, or go back to the previous frontend image.

**Recovered when:** Fewer than five page loads fail in 30 minutes.

**Possible false alarm:** A few visitors with a very old browser. Anybody can send false events to the public address. If the site works on several devices and nobody complains, look for many `POST /api/frontend/status` requests from one address in the Nginx log.

## FrontendScriptErrors

**Owner:** Frontend

An error in the app's own code that did not replace the page. Failed API calls and errors of browser extensions are not counted.

1. Use the pages that changed in the last deployment with the browser console open.
2. Check that booking, top-up and sign-in still respond to every button.
3. Fix the error, or go back to the previous frontend image.

**Recovered when:** Less than 5% of page loads have an error.

**Possible false alarm:** Anybody can send false events to the public address. If the site works on several devices and nobody complains, look for many `POST /api/frontend/status` requests from one address in the Nginx log.

## FrontendVersionMismatch

**Owner:** Server

Both images are built from every commit on `main`, so new page loads should match the backend within minutes.

1. Compare the running images: `docker inspect -f '{{.Name}} {{.Created}} {{.Image}}' giki_wallet_frontend giki_wallet_backend`.
2. Read the end of `deploy.log`, and check in GitHub Actions that *Build & Deploy* succeeded for both images.
3. Let the deployment finish, or run it again. If the old version is there on purpose, use the same commit for both.

**Recovered when:** Most page loads come from the backend's commit.

**Possible false alarm:** Someone rolled back only one of the two, or browsers still have the old start page in their cache.

## FrontendNotReporting

**Owner:** Frontend

Every page load reports `started`. Without these reports, the other frontend alerts stay silent.

1. Open the site with the browser's network panel. `POST /api/frontend/status` should return 204.
2. 404: the server's Nginx or an older backend does not know the address. 429: too many reports arrive, see [FrontendBroken](#frontendbroken).
3. No request at all: an older frontend is running, or it was not built for production.

**Recovered when:** A browser reports a page load.

**Possible false alarm:** Students kept an old page open and nobody loaded a new one for an hour.

## BackendNotReady

**Owner:** Backend

`/api/ready` has failed for two minutes. It fails when the backend is stopped or cannot get a working database connection within 1.5 seconds.

1. Check for a database alert and start there if one is firing.
2. `docker logs --tail 100 giki_wallet_backend` and look for `READINESS: database check failed`, which gives the reason.
3. No such line means requests are not reaching the backend: check that it is running, then nginx. The site switch also closes the API, see [FrontendUnavailable](#frontendunavailable).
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

## SecurityEventsNotSaved

**Owner:** Backend

Sign-ins and admin changes still work, but their record is missing from the security log.

1. `docker logs --since 1h giki_wallet_backend 2>&1 | grep 'security event not saved'` gives the action and the reason.
2. If the database had a problem at that time, fix that first.
3. For a missing admin change, compare the current setting, trip or user with what the admins remember. Write down what you find, because the log cannot be completed later.

**Recovered when:** No event was lost for 15 minutes.

**Possible false alarm:** A restart of the database during a sign-in. The event is still lost. Callers that hang up before their event is saved are counted under `canceled` and do not raise this alert.

## SignInFailuresHigh

**Owner:** Backend

1. Look at *Sign-ins* in the system overview dashboard. If successful sign-ins stopped, sign-in is probably broken: check for a recent deployment, and read the backend logs for `/auth/signin`.
2. If they continue, open the security log in the admin panel. Many accounts from one address, or one account many times, is password guessing. The campus shares one address, so do not block that one.
3. For guessing from outside, block the address in the firewall or Cloudflare, and ask the owner of any account that was signed in to from there to reset the password.

**Recovered when:** Failures return to under three for each success.

**Possible false alarm:** A script or an old app version that repeats a wrong password.

## SignInCaptchaRejecting

**Owner:** Backend

Students cannot sign in, because Turnstile rejects them before the password is checked.

1. Did a deployment or a Cloudflare change come just before? Compare the site key, the secret and `TURNSTILE_HOSTNAMES`. Do not paste the secret anywhere.
2. Try to sign in with a browser. If the check does not appear, the frontend was probably built without its site key.
3. In the security log, see whether the failures come from many users or from one, which could be a bot.

**Recovered when:** Under half of the sign-ins are rejected.

**Possible false alarm:** One bot that keeps sending requests without a valid check.

## BookingServerErrors

**Owner:** Backend

Hold, confirm or cancel requests return 5xx. Full trips and validation errors are 4xx and are not counted.

1. Look at the pool and PostgreSQL alerts first: connection waits were part of the November incident.
2. Read backend logs for the affected route.

**Recovered when:** No new 5xx for five minutes.

**Possible false alarm:** Three unrelated errors in five minutes.

## BookingSystemFailures

**Owner:** Backend

Students are trying to book and the system is failing them. In Prometheus, `sum by (operation, result) (increase(giki_booking_operations_total[15m]))` shows which fault it is.

1. `pool_timeout` or `gave_up`: requests cannot get a database connection. Follow [DatabasePoolExhausted](#databasepoolexhausted). Do not just raise the pool size.
2. `request_timeout`: requests ran into their 30 second limit. Check the database pool, then [PostgreSQLLongTransaction](#postgresqllongtransaction) and lock waits.
3. `db_error`: check the PostgreSQL alerts, then the backend logs.
4. `dependency_error`: the backend cannot reach Cloudflare Turnstile, or Cloudflare refuses our secret. Check Cloudflare's status page and outgoing internet access.
5. `internal`: read the backend logs. A new error code that nobody has classified also counts here, and so does a missing quota rule.
6. Before telling students to try again, check a few of them in the admin panel: a confirmation can succeed although its answer was lost.

**Recovered when:** Under 20% of requests fail for five minutes.

**Possible false alarm:** Five failures at a quiet time, when 20% is only a few requests.

## BookingRequestsStalled

**Owner:** Backend

Requests are waiting and have not failed yet. Browsers give up after 60 seconds, so this comes before the error alerts.

1. Compare `giki_backend_db_pool_connections{state="acquired"}` with `giki_backend_db_pool_max_connections`. If they are equal, follow [DatabasePoolExhausted](#databasepoolexhausted).
2. If the pool has room, look for a lock: `SELECT pid, wait_event_type, now() - xact_start AS age, left(query, 80) FROM pg_stat_activity WHERE state <> 'idle' ORDER BY age DESC LIMIT 20;`
3. Save that output before restarting the backend. A restart clears the wait and the evidence.

**Recovered when:** Fewer than five requests have waited for over 15 seconds.

**Possible false alarm:** One user whose many requests wait for the same lock.

## BookingCaptchaRejecting

**Owner:** Backend

Turnstile answers, but rejects the students. `BookingSystemFailures` covers Turnstile being unreachable.

1. Did a deployment or a Cloudflare change come just before? Compare the site key, the secret and `TURNSTILE_HOSTNAMES`. Do not paste the secret anywhere.
2. Try a booking in a browser. If the check does not appear, the frontend was probably built without its site key.
3. In the audit log, see whether the failures come from many users or from one, which could be a bot.

**Recovered when:** Under half of the attempts are rejected.

**Possible false alarm:** One user or bot that keeps sending requests without a valid check.

## BookingsNotCompleting

**Owner:** Backend

Students get seats but nobody finishes, so something between the hold and the confirmation is broken.

1. `sum by (result) (increase(giki_booking_operations_total{operation="confirm"}[30m]))` shows why confirmations fail.
2. If there are almost no confirm requests, the fault is in the frontend. Try a booking and read the browser console.
3. `hold_expired` for everyone suggests a slow page or a wrong server clock.
4. `insufficient_funds` for everyone suggests that top-ups are failing. Check the payment alerts.

**Recovered when:** One booking is confirmed.

**Possible false alarm:** Fifteen holds at a quiet time that students really abandoned.

## ExpiredHoldsNotReleased

**Owner:** Backend

Seats stay blocked and trips look full although nobody is booking them.

1. `docker logs --since 1h giki_wallet_backend 2>&1 | grep cleanup-hold` shows the failures.
2. If there are none, the cleanup may be stuck on a database lock or may have stopped. Check for long transactions as in [BookingRequestsStalled](#bookingrequestsstalled).
3. Do not delete holds by hand: the seat count would then be wrong.

**Recovered when:** No hold has been expired for more than 10 minutes.

**Possible false alarm:** A very large number of holds expiring together. The cleanup releases 50 every 30 seconds.

## SeatCountMismatch

**Owner:** Backend and Transport

`giki_booking_seat_mismatch_trips` shows the kind. `too_many_free` could sell more seats than the bus has. `too_few_free` hides seats that could be sold.

1. Find the trips (read-only):
   ```sql
   SELECT t.id, t.departure_time, t.total_capacity, t.available_seats,
          (SELECT count(*) FROM giki_transport.tickets k WHERE k.trip_id = t.id AND k.status = 'CONFIRMED') AS tickets,
          (SELECT count(*) FROM giki_transport.trip_holds h WHERE h.trip_id = t.id) AS holds
   FROM giki_transport.trip t
   WHERE t.departure_time > NOW() AND t.manual_status IS DISTINCT FROM 'CANCELLED';
   ```
2. For `too_many_free`, tell Transport before the bus fills up.
3. A trip that was cancelled and then opened again shows up here, because cancelling does not return its seats.
4. Find the cause before correcting a trip. Saving the trip with the same capacity in the admin panel recalculates its free seats.

**Recovered when:** Every upcoming trip adds up.

**Possible false alarm:** None known. Old mismatches show up when this is first installed.

## BookingMetricsStale

**Owner:** Backend

The backend reads seat counts and holds once a minute for monitoring, and that has stopped working. Bookings are not affected.

1. `docker logs --since 1h giki_wallet_backend 2>&1 | grep 'BOOKING METRICS'` gives the reason.
2. A statement timeout means that the query became too slow or something locks the trip tables.

**Recovered when:** `giki_booking_state_refresh_timestamp_seconds` is under two minutes old.

**Possible false alarm:** None known.

## JobsNotProcessed

**Owner:** Backend

Ten workers inside the backend share one queue for emails and payment rechecks. `is_alive` on the worker status page does not prove that they work: it only shows that another timer is running.

1. `giki_jobs_due` shows how many jobs wait and of which type. `sum(giki_jobs_processing{age="under_15m"})` shows how many are running.
2. If about ten are running, every worker is busy or blocked. Slow answers from Microsoft can do this, because all emails wait for one sign-in. Check `giki_payment_gateway_request_duration_seconds` for a slow JazzCash.
3. If none are running, the workers cannot fetch jobs, and they do not log this. Check [DatabasePoolExhausted](#databasepoolexhausted) and look for locks on `giki_wallet.jobs`.
4. Restarting the backend restarts the workers. Waiting jobs are kept. Jobs that are running at that moment get stuck, see [JobsStuck](#jobsstuck).

**Recovered when:** No job has waited for more than 5 minutes.

**Possible false alarm:** Hundreds of emails queued at once, such as when a full trip is cancelled, while Microsoft is slow.

## EmailsFailing

**Owner:** Backend

Verification, password reset and ticket emails go through Microsoft Graph. An email is tried four times, one minute apart, and then given up.

1. See the reasons, without the personal data in the other columns:
   ```sql
   SELECT job_type, status, left(last_error, 120) AS error, count(*)
   FROM giki_wallet.jobs
   WHERE job_type LIKE 'SEND%' AND last_error IS NOT NULL AND updated_at > NOW() - INTERVAL '1 hour'
   GROUP BY 1, 2, 3 ORDER BY 4 DESC;
   ```
2. `token fetch failed with status: 401` or `400`: the Microsoft client secret has probably expired. Ask whoever manages the Microsoft 365 tenant for a new one. Do not paste it anywhere.
3. `graph api returned status: 403`: the app lost its permission to send. `429`: Microsoft is limiting us.
4. Timeouts or connection errors: check Microsoft's service status and the server's outgoing internet access.
5. Emails that were given up are not sent again when it recovers. Tell the affected students to request a new password reset, and handle unverified accounts with an admin.

**Recovered when:** More emails were sent than failed in the last 15 minutes.

**Possible false alarm:** Three emails failing at a quiet time for unrelated reasons.

## JobsGivenUp

**Owner:** Backend

1. Run the query in [EmailsFailing](#emailsfailing), without its `job_type` filter if it finds nothing.
2. An email for one person: contact them if it was a verification, new account or password reset email. A ticket is valid without its email.
3. `RECONCILE_PAYMENT`: the next sweep checks the payment again. Look at the payment alerts to see whether that works.
4. `unknown job type` means that the code creates a job that the worker cannot handle.

**Recovered when:** No job has been given up for 15 minutes. The job itself stays failed.

**Possible false alarm:** One bad address.

## JobsStuck

**Owner:** Backend

The job was running when the backend stopped, so its result was never saved.

1. Compare the time with the last deployment:
   ```sql
   SELECT id, job_type, created_at, updated_at FROM giki_wallet.jobs
   WHERE status = 'PROCESSING' AND updated_at < NOW() - INTERVAL '15 minutes' ORDER BY updated_at DESC LIMIT 50;
   ```
2. An email may or may not have been sent. Contact the person if it was a verification, new account or password reset email.
3. `RECONCILE_PAYMENT`: nothing to do, the next sweep creates a new job.
4. Stuck jobs without a restart mean that a worker hangs. Save the backend logs before you restart.
5. Do not read or share the `payload` column. It holds names, links and passwords of new accounts.

**Recovered when:** The job is 24 hours old. Older ones stay visible as `giki_jobs_processing{age="over_24h"}`.

**Possible false alarm:** None known.

## PaymentSweepStopped

**Owner:** Backend

Every 3 minutes a sweep queues a recheck for each top-up without a result. This is how a payment that JazzCash confirms late still reaches the wallet.

1. `giki_scheduled_task_overdue_seconds` shows every scheduled task. If trips are overdue too, the shared timer has stopped. Save the backend logs, then restart the backend.
2. If only the sweep is overdue, it keeps failing: `docker logs --since 1h giki_wallet_backend 2>&1 | grep -i reconciliation`.
3. If [JobsNotProcessed](#jobsnotprocessed) or a payment alert is firing, start there.
4. Do not mark payments as failed or successful by hand. Our records cannot prove that a customer was not charged.

**Recovered when:** Every unfinished payment has a recheck queued or was checked recently.

**Possible false alarm:** The first minutes after the backend was down for a while.

## TripStatusNotUpdating

**Owner:** Backend

A timer opens and closes trips once a minute. Booking itself compares the times directly, so students can usually still book, but the stored status is wrong.

1. In `giki_scheduled_task_overdue_seconds`, check `payment_sweep` as well. If it is also growing, follow [PaymentSweepStopped](#paymentsweepstopped): that is more urgent.
2. `docker logs --since 1h giki_wallet_backend 2>&1 | grep -iE 'opening trips|closing trips'` shows failures.
3. If there are none, the timer has stopped or waits for a lock on the trip table. Save the logs, then restart the backend.

**Recovered when:** Every trip has the status that its times call for.

**Possible false alarm:** None known.

## CleanupOverdue

**Owner:** Backend

Not urgent, but expired tokens and old job contents should not stay in the database.

1. `giki_scheduled_task_overdue_seconds{task=~"prune_.*"}` shows which clean-up is late.
2. `docker logs --since 6h giki_wallet_backend 2>&1 | grep -i pruning` shows failures.
3. The clean-up first runs an hour after a start. Frequent restarts or a [restart loop](#backenddown) keep postponing it.

**Recovered when:** The next hourly clean-up succeeds.

**Possible false alarm:** Many deployments in a row, less than an hour apart.

## JobMetricsStale

**Owner:** Backend

The backend reads the job queue once a minute for monitoring, and that has stopped working. The jobs themselves are not affected.

1. `docker logs --since 1h giki_wallet_backend 2>&1 | grep 'JOB METRICS'` gives the reason.
2. A statement timeout means that the query became too slow or something locks the job table. Failed jobs are never deleted, so check the size of the table.

**Recovered when:** `giki_jobs_state_refresh_timestamp_seconds` is under two minutes old.

**Possible false alarm:** None known.

## PaymentCredentialsRejected

**Owner:** Backend, with Finance

JazzCash answered with a code for wrong merchant details or a request it does not allow (101, 110, 111 or 115). This is what a changed password or integrity salt looks like, as in December.

1. Ask Finance whether JazzCash sent new credentials. Exchange them privately, never in Discord.
2. Turn on the JazzCash outage banner in the admin settings. It stops new top-ups.
3. Update the credentials on the server, restart the backend, then turn the banner off.
4. Afterwards, compare the affected period with JazzCash's settlement report.

**Recovered when:** A top-up succeeds. The alert clears up to an hour later.

**Possible false alarm:** JazzCash refusing single transactions with code 111.

## PaymentGatewayFailing

**Owner:** Backend

Over half of wallet top-ups got a timeout, an error, an unreadable or badly signed answer, or a code we do not know.

1. Prometheus: `sum by (result) (increase(giki_payment_gateway_requests_total{operation="mwallet"}[1h]))` shows the kind of failure.
2. `docker logs --since 1h giki_wallet_backend 2>&1 | grep 'response diagnostic'` describes the answers without customer data.
3. If it lasts, turn on the JazzCash outage banner and contact JazzCash.
4. **Do not tell customers that they were not charged,** and do not mark payments as failed by hand. The payment may have gone through.

**Recovered when:** Most new top-ups get a normal answer.

**Possible false alarm:** A few failures at a quiet time.

## PaymentInquiryFailing

**Owner:** Backend

Over half of status checks fail. Top-ups are credited only after a status check, so paid ones wait.

1. Prometheus: `sum by (result) (increase(giki_payment_gateway_requests_total{operation="inquiry"}[1h]))`.
2. `missing_hash` or `invalid_hash` can mean a changed integrity salt: follow PaymentCredentialsRejected.
3. Otherwise contact JazzCash. The backend keeps retrying, so nothing has to be entered by hand.

**Recovered when:** Status checks work again and `giki_payment_pending{age="10m_to_24h"}` falls.

**Possible false alarm:** One payment checked repeatedly at a quiet time.

## WalletTopUpsNotSucceeding

**Owner:** Backend

Five different students have tried a wallet top-up at least 10 minutes ago and none has worked since the last success. It works at any traffic level and does not depend on the cause.

1. Check for another payment alert and start there.
2. The payments dashboard shows the recent failures by reason. The gateway transactions page in the admin panel shows the single payments.
3. Check that the backend runs the expected version: `giki_backend_build_info`.

**Recovered when:** One wallet top-up succeeds. It keeps firing while top-ups are paused, because no new one can succeed.

**Possible false alarm:** Five students in a row who never confirmed on their phone.

## CardTopUpsNotSucceeding

**Owner:** Backend

Eight different students have started a card top-up since the last one that worked. Cards are entered on JazzCash's page, so the backend cannot see why.

1. Prometheus: `sum by (result) (increase(giki_payment_gateway_requests_total{operation="card_callback"}[1d]))`. No callbacks at all means that JazzCash is not sending students back to us. The callback address is public, so treat these counts as a hint only.
2. Check the return URL and merchant settings with JazzCash.

**Recovered when:** One card top-up succeeds.

**Possible false alarm:** Students who opened the payment page and left. Raise the threshold if this is common.

## PaymentNotCredited

**Owner:** Backend, with Finance

JazzCash confirmed a payment, but the customer's wallet has no deposit. The backend retries by itself; this alert means that the retries are not working.

1. `docker logs --since 1h giki_wallet_backend 2>&1 | grep payment-integrity` gives the reason.
2. Check that background jobs are running with step 1 of [JobsNotProcessed](#jobsnotprocessed). *Worker status* in the admin panel can say "Healthy" while they are stopped.
3. Do not edit the ledger or the payment by hand. Fix the cause and let the retry add the credit, or it may be credited twice.

**Recovered when:** `sum(giki_payment_uncredited)` is 0.

**Possible false alarm:** None known. It also covers successful payments of the last 90 days, so old cases appear when monitoring is first installed.

## PaymentCreditedNotSuccess

**Owner:** Backend, with Finance

A top-up has a wallet deposit, but its payment record is not SUCCESS. The customer has the money; reports are wrong.

1. An authorized person finds the records with a read-only query on `gateway_transactions` and `transactions` (type `JAZZCASH_DEPOSIT`). Keep the results out of Discord and GitHub.
2. Compare them with JazzCash's settlement report before any correction.

**Recovered when:** `giki_payment_credited_not_success` is 0, or the record is over 90 days old.

**Possible false alarm:** Old records from before payment fix #89. If Finance has reviewed them, add a silence with an end date.

## PaymentsStuckPending

**Owner:** Backend

Wallet top-ups should get a result within minutes, but at least five have waited longer than 10.

1. Check whether PaymentInquiryFailing is firing.
2. If not, the background checks may have stopped: look for JobsNotProcessed or [PaymentSweepStopped](#paymentsweepstopped). Do not rely on *Worker status* in the admin panel, which can say "Healthy" while they are stopped.

**Recovered when:** Fewer than five are waiting.

**Possible false alarm:** A busy period in which many students leave the prompt on their phone unanswered.

## PaymentsUnresolvedForDay

**Owner:** Backend, with Finance

A wallet top-up is still undecided after 24 hours. The backend keeps asking JazzCash about it, about every 6 hours.

1. Prometheus: `sum by (result) (increase(giki_payment_rechecks_total[1d]))`. Mostly `gateway_error` means that status checks do not work: follow [PaymentInquiryFailing](#paymentinquiryfailing). No rechecks at all means that they have stopped: follow [PaymentSweepStopped](#paymentsweepstopped).
2. Mostly `undecided` means that JazzCash answers without a final result. An authorized person finds the payment on the gateway transactions page, and Finance asks JazzCash about it or checks the settlement report.
3. Do not mark it as failed or credit it by hand. When JazzCash confirms a result, the next check saves it.

**Recovered when:** Every wallet top-up older than a day has a final result.

**Possible false alarm:** A student who never answered the prompt on their phone, if JazzCash does not report that as a failure. If Finance has reviewed the payment, add a silence with an end date.

## PaymentMetricsStale

**Owner:** Backend

The backend reads payment records once a minute for monitoring, and that has stopped working. Payments are not affected.

1. `docker logs --since 1h giki_wallet_backend 2>&1 | grep 'PAYMENT METRICS'` gives the reason.
2. A statement timeout means that the queries became too slow or something locks the payment table.

**Recovered when:** `giki_payment_state_refresh_timestamp_seconds` is under two minutes old.

**Possible false alarm:** None known.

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

## PostgreSQLLockWaits

**Owner:** Database

One session holds a lock that the others need. In November, this kind of queue used up every connection.

1. Find who blocks whom. This shows no query text, because that can contain personal data:
   ```sql
   SELECT b.pid AS blocker, cardinality(pg_blocking_pids(b.pid)) > 0 AS waits_too, b.application_name, b.state,
          NOW() - b.xact_start AS open_for, count(*) AS blocked
   FROM pg_stat_activity w CROSS JOIN LATERAL unnest(pg_blocking_pids(w.pid)) AS p(pid) JOIN pg_stat_activity b ON b.pid = p.pid
   GROUP BY 1, 2, 3, 4, 5 ORDER BY waits_too, blocked DESC;
   ```
2. The first row, where `waits_too` is `f`, is the cause. The others only pass the wait on.
3. If it is a forgotten `psql` or admin tool session, ask its user to finish it.
4. Do not end a backend session without the backend owner. `SELECT pg_terminate_backend(<pid>)` rolls its transaction back, but a payment or email outside the database may already have happened.

**Recovered when:** Fewer than five queries wait for locks.

**Possible false alarm:** A migration that changes a busy table.

## PostgreSQLLongTransaction

**Owner:** Database

1. Find it, and whether it blocks others with the query under [PostgreSQLLockWaits](#postgresqllockwaits):
   ```sql
   SELECT pid, usename, application_name, state, wait_event_type, NOW() - xact_start AS open_for
   FROM pg_stat_activity WHERE xact_start < NOW() - INTERVAL '1 minute' ORDER BY xact_start;
   ```
2. `idle in transaction` means that the program does nothing while it holds the transaction. For the backend, that is a bug: save its log and tell the backend owner.
3. `active` with `Lock` means that it waits for another session.
4. The rule for ending a session under PostgreSQLLockWaits applies here too.

**Recovered when:** No transaction is older than a minute.

**Possible false alarm:** A migration, or somebody working in `psql`. `pg_dump` is left out.

## PostgreSQLDeadlocks

**Owner:** Backend

PostgreSQL resolved the deadlock itself, so nothing hangs. The cancelled request failed and was rolled back.

1. `docker logs --since 30m giki_wallet_db 2>&1 | grep -A8 'deadlock detected'` names the processes and tables. Do not share the output, because it contains query text.
2. One deadlock can be chance. Repeated ones mean that two parts of the backend lock the same rows in a different order. Report which two.

**Recovered when:** 15 minutes have passed without another deadlock.

**Possible false alarm:** A migration or a manual change during traffic.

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

## ContainerRestarting

**Owner:** Server

Docker keeps restarting a container that exits by itself.

1. Save the reason first, because the next deployment deletes the log: `docker logs --tail 100 <container>`.
2. For the backend, a missing or wrong setting is the usual cause, and the log names it. Compare the variable names in the deployment `.env` with `docker-compose.yml`. Do not paste values anywhere.
3. `docker inspect <container> --format "{{.State.ExitCode}} {{.State.OOMKilled}}"`. Exit code 137 often means that it ran out of memory.
4. If it began with a deployment, fix or revert the change in Git. `deploy.sh` then rolls it out.

**Recovered when:** There were fewer than three restarts in the last 15 minutes.

**Possible false alarm:** None known. Deployments and `docker restart` do not count.

## ContainerNotRunning

**Owner:** Server

A container of the wallet or of monitoring is stopped or does not exist.

1. `docker ps -a` shows its state and exit code, and `docker logs --tail 100 <container>` the reason.
2. `deploy.sh` starts the backend, frontend and nginx again within two minutes. If it did not, see [DeploymentFailing](#deploymentfailing).
3. It does not start the database. Check the disk and the database log before you start it.

**Recovered when:** The container is running.

**Possible false alarm:** Somebody stopped or renamed it on purpose. Remove a container that is no longer needed.

## ContainerUnhealthy

**Owner:** Server

The container runs, but Docker's health check fails.

1. `docker inspect <container> --format "{{json .State.Health}}"` shows the last results.
2. For the backend, `/health` does not answer. Look for [DatabasePoolExhausted](#databasepoolexhausted), [HostCpuHigh](#hostcpuhigh) and crashes in its log.
3. Save the log. `deploy.sh` replaces an unhealthy application container on its next run, which deletes the log.

**Recovered when:** A health check succeeds.

**Possible false alarm:** None known.

## ContainerLogLarge

**Owner:** Server

The log has no size limit, or the limit is not in use.

1. Look at the end of the log for a message that repeats: `docker logs --tail 50 <container>`.
2. For wallet containers, add the limit as described under *Log limits* in the [README](README.md#log-limits). It takes effect when the container is recreated, which also deletes the old log.
3. For containers of other projects, tell their owner. Do not delete the log file: Docker keeps it open, so the space is not freed.

**Recovered when:** The container's log files are under 1 GB together.

**Possible false alarm:** None known.

## DeploymentFailing

**Owner:** Server

`deploy.sh` retries every two minutes, but keeps failing. If the application is down as well, other alerts say so.

1. `grep -a ERROR /opt_2/giki-wallet-deploy/deploy.log | tail -5` shows the reason.
2. `migrations failed`: the old backend is still running. Read `docker logs giki_wallet_migrations`, and involve the backend owner before you change the database by hand.
3. `did not become ready`: see [ContainerRestarting](#containerrestarting).
4. `pull failed`: check the network, the disk and the login to ghcr.io.
5. `Another deployment is already running` for a long time: find the process with `pgrep -af deploy.sh`. A long migration may be normal, so do not kill it without the backend owner.
6. Do not delete `.deploy-pending`. It makes sure that an unfinished deployment is repeated.

**Recovered when:** A run ends with `No changes.` or `Deploy complete.`

**Possible false alarm:** A migration that takes over 20 minutes.

## AutoDeployStopped

**Owner:** Server

Cron no longer runs `deploy.sh`, or its log cannot be written.

1. `systemctl status cron`, and look for the `deploy.sh` line with `sudo crontab -l`. It may also be in another user's crontab.
2. Check the free disk space and who owns `deploy.log`.
3. Before you turn it on again, check what was merged since: all of it goes live at once.

**Recovered when:** `deploy.sh` writes to its log again.

**Possible false alarm:** Automatic deployment was paused on purpose, or a migration runs for over 15 minutes.

## ProcessKilledOutOfMemory

**Owner:** Server

The kernel killed a process because the server or a container reached its memory limit.

1. `sudo journalctl -k --since "1 hour ago" | grep -i "killed process"` names it.
2. For the backend, look at `go_memstats_heap_inuse_bytes` over the last days. Steady growth is a leak.
3. For PostgreSQL, all connections were reset. Check that the backend recovered.
4. Raise a limit in Compose only if the server has enough free memory.

**Recovered when:** 15 minutes have passed without another kill.

**Possible false alarm:** A process of another project on this server.

## HostInodesLow

**Owner:** Server

Many small files use up the inodes.

1. `df -i` shows the disk, and `sudo du --inodes -xd2 / | sort -n | tail` the folders.
2. `docker system df` shows unused images and build cache. `docker builder prune` removes the build cache only. Never delete Docker volumes or PostgreSQL files.

**Recovered when:** Over 15% are free.

**Possible false alarm:** None known.

## HostCpuHigh

**Owner:** Server

Nearly all CPU time of the server has been in use for 15 minutes.

1. `docker stats --no-stream` and `top` show what uses it.
2. For PostgreSQL, look for long queries in `pg_stat_activity`. For the backend, compare with the request rate.
3. During a booking window, high load can be normal. Look at [BookingRequestsStalled](#bookingrequestsstalled) before you restart anything.

**Recovered when:** Use is under 90%.

**Possible false alarm:** A long backup or image build.

## HostStatusMissing

**Owner:** Server

`giki-host-status` runs from cron once a minute. Until it works again, alerts about containers and deployments cannot be trusted.

1. Run it by hand and read the error: `sudo /usr/local/sbin/giki-host-status`. No output means that it worked.
2. `ls -l /var/lib/giki-monitoring/` shows the time of the last report. If it is old, check `/etc/cron.d/giki-host-status` and `journalctl -t giki-host-status`.
3. If it hangs or Docker does not answer, check `systemctl status docker`. Restarting Docker restarts every container.
4. If `giki_deploy_last_success_timestamp_seconds` is missing from the file, it found no `No changes.` or `Deploy complete.` line in `deploy.log`. Either the log was just emptied, or `deploy.sh` on the server words it differently.

**Recovered when:** A complete report is less than five minutes old.

**Possible false alarm:** The first minutes after an installation or after `deploy.log` was emptied.

## BackupOverdue

**Owner:** Server

The server makes a backup every day at 20:00 UTC. The check looks for the newest file that is complete and contains the wallet database.

1. `sudo /usr/local/sbin/giki-backup status` names files that are incomplete or damaged.
2. `ls -lt /opt_2/giki-wallet-deploy/backups | head` shows whether a new file was written at all. If not, look for the backup job with `crontab -l` as the account that owns the folder, and check the free disk space.
3. Run the existing backup script by hand once the cause is fixed. Do not set up a second one.
4. Old backups are deleted after 7 days. If this has lasted for several days, first copy the last good file to another folder.

**Recovered when:** A complete backup is less than 26 hours old.

**Possible false alarm:** None known.

## BackupTooSmall

**Owner:** Database

The file is complete, but much smaller than before.

1. Compare the sizes: `ls -lt /opt_2/giki-wallet-deploy/backups | head`.
2. Keep the last large file safe before it is deleted: copy it to another folder that only root can read.
3. Find out whether data was deleted from the database, or whether the backup script now leaves something out. Large tables are `giki_wallet.jobs`, `system_audit_logs` and `payment_audit_log`.

**Recovered when:** The size is back, or the larger backups are more than a week old.

**Possible false alarm:** Somebody deleted old data on purpose, or changed the compression.

## BackupOffsiteMissing

**Owner:** Server

All backups are on the same disk as the database. This alert keeps firing until copies to another place are set up and confirmed, as described under *Off-site copies* in the [README](README.md#off-site-copies).

1. If copies are already set up, check the log of that job and whether the other place can be reached.
2. If the hosting owner already copies the whole server, ask how old the copy is, whether it is encrypted, and how to get it back. Then have that confirmed regularly.
3. Never put a backup in Discord, email, a public link or the repository. It contains personal and financial data.

**Recovered when:** A copy was confirmed in the last two days.

**Possible false alarm:** The copy works, but nothing touches the marker file.

## RestoreTestOverdue

**Owner:** Database

A backup that was never restored is only a hope.

1. Run the test in a quiet hour and read its result: `sudo /usr/local/sbin/giki-backup restore-test`. It uses its own container without a network, and never the real database.
2. `cannot be restored` comes with an error code. Try the backup from the day before. If that fails too, tell the database owner today: there may be no usable backup.
3. `row counts differ` or `missing or empty`: treat the backup as incomplete, see [BackupTooSmall](#backuptoosmall).
4. `not enough free disk space` or `did not start`: the backup itself may be fine. Fix that and repeat the test.

**Recovered when:** A restore test passes.

**Possible false alarm:** The first test after the installation has not run yet.

## BackupLedgerMismatch

**Owner:** Payments

The backup is fine, but its data breaks a rule: the entries of each transaction add up to zero, and the latest balance of each wallet is the sum of its entries.

1. Find them in the real database. This only reads:
   ```sql
   SELECT 'transaction' AS kind, transaction_id AS id FROM giki_wallet.ledger GROUP BY transaction_id HAVING sum(amount) <> 0
   UNION ALL
   SELECT 'wallet', wallet_id FROM giki_wallet.ledger GROUP BY wallet_id
   HAVING sum(amount) <> (array_agg(balance_after ORDER BY created_at DESC, id DESC))[1];
   ```
2. Do not correct balances by hand. Give the list to the payments owner, and keep it out of Discord.
3. Compare the dates with earlier incidents. Old entries can come from errors that were fixed since.

**Recovered when:** A restore test of a newer backup finds no mismatch.

**Possible false alarm:** None known.

## BackupStatusMissing

**Owner:** Server

`giki-backup status` runs from cron once an hour. Until it works again, alerts about backups cannot be trusted.

1. Run it by hand and read the error: `sudo /usr/local/sbin/giki-backup status`.
2. Check `/etc/cron.d/giki-backup` and `journalctl -t giki-backup`.
3. If the backup folder was moved, set `BACKUP_DIR` in the cron file.

**Recovered when:** A report is less than three hours old.

**Possible false alarm:** The first hour after an installation.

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
