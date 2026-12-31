# Background jobs: recovery, shutdown and rollout

## How it works

- `updated_at` identifies a claim. Each claim gets a new value, and a worker may complete, fail or release a job only while the job is `PROCESSING` with exactly that value. If no row matches, the job was recovered in the meantime: the worker logs it and changes nothing.
- Each job has a time limit, which cancels its requests and queries. The job then counts as failed and is retried.
- Once a minute, jobs that have been `PROCESSING` for more than 5 minutes are requeued. This uses up a retry, so a job runs at most four times. After that it becomes `FAILED`.
- `FAILED` jobs are deleted after 7 days, like `COMPLETED` ones.

| Limit | Value | Reason |
|---|---|---|
| Email | 75 seconds | Sign-in and send, at most 30 seconds each |
| `RECONCILE_PAYMENT` | 90 seconds | One JazzCash request of at most 45 seconds, then the wallet update |
| Claiming a job, saving its result | 5 seconds each | Single-row updates |
| Requeued after | 5 minutes | At most 100 seconds for all of the above, plus more than 3 minutes of margin |

If you raise a limit, `TestStaleThresholdExceedsTimeLimits` checks that the margin is still there.

## Jobs can run more than once

The database cannot undo what a job already did outside it. A job runs again if its worker died, timed out or lost the database after the work but before saving the result.

- **Emails** can arrive twice. Microsoft Graph has no key that would prevent it. The alternative is to lose emails.
- **Payment rechecks** are safe to repeat. The check only asks JazzCash for the status. The wallet credit and the payment status commit together, and a unique deposit reference allows one credit per payment. A repeated recheck may queue a second follow-up, which finds the payment settled.

## Shutdown

On `SIGTERM`, no new job is claimed. Requests and running jobs get 6 seconds. Jobs still running are then cancelled and have 2 seconds to save that for a retry. A job that saves nothing is recovered after 5 minutes. This fits in the 10 seconds that Docker allows by default, so the Compose file does not change.

## First deployment

There is no migration and nothing to do in a certain order. `docker compose up -d` stops the old backend before it starts the new one. The old version does not check claims, so do not run both at once.

**Jobs already stuck in `PROCESSING`** are requeued within about a minute of the start, however old they are, if they have retries left. So old emails would be sent now: outdated ticket emails, or password links that have expired. Count them before merging, because merging deploys:

```sql
SELECT job_type,
       count(*) FILTER (WHERE retry_count < max_retries) AS will_run_again,
       count(*) FILTER (WHERE retry_count >= max_retries) AS will_be_failed,
       min(updated_at) AS oldest, max(updated_at) AS newest
FROM giki_wallet.jobs
WHERE status = 'PROCESSING' AND updated_at < NOW() - INTERVAL '5 minutes'
GROUP BY job_type;
```

Jobs in `will_be_failed` have no retries left: they become `FAILED` and do not run. Run the query shortly before merging. Jobs that the restart itself interrupts are not in the count. `TestRolloutQueryMatchesRecovery` runs this query and checks that it agrees with the recovery.

To keep old emails from being sent, close them first. This example keeps those of the last day:

```sql
UPDATE giki_wallet.jobs
SET status = 'FAILED', last_error = 'closed before stale job recovery was deployed'
WHERE status = 'PROCESSING' AND job_type LIKE 'SEND%' AND updated_at < NOW() - INTERVAL '24 hours';
```

`updated_at` stays as it is, so this does not trigger the `JobsGivenUp` alert. The first hourly cleanup deletes all `FAILED` jobs older than 7 days, including these. Export them first if you need them. Until that cleanup, about an hour after the start, `CleanupOverdue` can fire once because of old `FAILED` jobs.

Stuck payment rechecks need nothing: they are safe to repeat.

**Rolling back** needs no database change. Jobs that are running at that moment get stuck again, as before.
