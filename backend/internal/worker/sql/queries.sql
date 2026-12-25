-- name: CreateJob :one
INSERT INTO giki_wallet.jobs (job_type, payload, run_at)
VALUES ($1, $2, $3)
RETURNING id;

-- name: FetchNextJob :one
-- updated_at identifies this claim: only its holder may complete, fail or release the job.
-- Every claim must get a new value, so it always moves forward, even if the clock does not.
UPDATE giki_wallet.jobs
SET status = 'PROCESSING',
    updated_at = GREATEST(clock_timestamp(), updated_at + INTERVAL '1 microsecond')
WHERE id = (
    SELECT id
    FROM giki_wallet.jobs
    WHERE status = 'PENDING' AND run_at <= NOW()
    ORDER BY run_at ASC
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: CompleteJob :execrows
-- Zero rows means the claim was lost: the job was recovered and may be running again.
UPDATE giki_wallet.jobs
SET status = 'COMPLETED', updated_at = NOW()
WHERE id = sqlc.arg('id')
  AND status = 'PROCESSING'
  AND updated_at = sqlc.arg('claimed_at');

-- name: FailJob :execrows
UPDATE giki_wallet.jobs
SET status = CASE WHEN retry_count < max_retries THEN 'PENDING'::text ELSE 'FAILED'::text END,
    last_error = sqlc.arg('last_error'),
    retry_count = retry_count + 1,
    run_at = CASE
        WHEN retry_count < max_retries THEN NOW() + INTERVAL '1 minute'
        ELSE run_at
    END,
    updated_at = GREATEST(clock_timestamp(), updated_at)
WHERE id = sqlc.arg('id')
  AND status = 'PROCESSING'
  AND updated_at = sqlc.arg('claimed_at');

-- name: ReleaseJob :execrows
-- Gives back a claimed job that was never started, so it does not use up a retry.
UPDATE giki_wallet.jobs
SET status = 'PENDING', updated_at = GREATEST(clock_timestamp(), updated_at)
WHERE id = sqlc.arg('id')
  AND status = 'PROCESSING'
  AND updated_at = sqlc.arg('claimed_at');

-- name: RecoverStaleJobs :many
-- Requeues jobs whose worker died. The attempt counts as a retry, because it may have run.
-- run_at restarts so that old jobs do not jump the queue.
UPDATE giki_wallet.jobs
SET status = CASE WHEN retry_count < max_retries THEN 'PENDING'::text ELSE 'FAILED'::text END,
    last_error = 'worker stopped before the job finished',
    retry_count = retry_count + 1,
    run_at = CASE WHEN retry_count < max_retries THEN NOW() ELSE run_at END,
    updated_at = GREATEST(clock_timestamp(), updated_at)
WHERE status = 'PROCESSING'
  AND updated_at < clock_timestamp() - make_interval(secs => sqlc.arg('stale_after_seconds')::int)
RETURNING id, job_type, status;

-- name: AutoOpenTrips :exec
-- Moves SCHEDULED -> OPEN
-- Trigger: Current Time >= (Departure - Open Offset)
UPDATE giki_transport.trip
SET status = 'OPEN', updated_at = NOW()
WHERE status = 'SCHEDULED'
  AND NOW() >= (departure_time - (booking_open_offset_minutes * INTERVAL '1 minute'));

-- name: AutoCloseTrips :exec
-- Moves OPEN -> CLOSED
-- Trigger: Current Time >= (Departure - Close Offset) OR Seats are 0
UPDATE giki_transport.trip
SET status = 'CLOSED', updated_at = NOW()
WHERE status = 'OPEN'
  AND (
    NOW() >= (departure_time - (booking_close_offset_minutes * INTERVAL '1 minute'))
        OR available_seats <= 0
);
-- name: GetJobStats :one
SELECT
    COUNT(*) FILTER (WHERE status = 'PENDING') as pending_count,
    COUNT(*) FILTER (WHERE status = 'PROCESSING') as processing_count,
    COUNT(*) FILTER (WHERE status = 'FAILED') as failed_count,
    COUNT(*) FILTER (WHERE status = 'COMPLETED' AND updated_at > NOW() - INTERVAL '1 hour') as completed_last_hour
FROM giki_wallet.jobs;

-- name: PruneCompletedJobs :exec
DELETE FROM giki_wallet.jobs
WHERE status = 'COMPLETED' AND updated_at < NOW() - INTERVAL '7 days';

-- name: PruneFailedJobs :exec
DELETE FROM giki_wallet.jobs
WHERE status = 'FAILED' AND updated_at < NOW() - INTERVAL '7 days';

-- name: PruneExpiredTokens :exec
DELETE FROM giki_wallet.access_tokens
WHERE expires_at < NOW() - INTERVAL '24 hours';

-- name: PruneExpiredRefreshTokens :exec
DELETE FROM giki_wallet.refresh_tokens
WHERE expires_at < NOW() - INTERVAL '24 hours';
