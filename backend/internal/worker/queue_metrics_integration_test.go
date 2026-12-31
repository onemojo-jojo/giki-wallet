package worker

import (
	"context"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Runs in a transaction that is rolled back, on an emptied table, so counts are exact.
func TestJobQueueStateFromDatabase(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `DELETE FROM giki_wallet.jobs`)
	require.NoError(t, err)

	const verify, recheck = "SEND_STUDENT_VERIFY_EMAIL", "RECONCILE_PAYMENT"
	add := func(jobType, status string, retries int, runAgo, updatedAgo time.Duration) {
		t.Helper()
		_, err := tx.Exec(ctx, `
			INSERT INTO giki_wallet.jobs (job_type, payload, status, retry_count, run_at, updated_at)
			VALUES ($1, '{}', $2, $3, NOW() - $4::interval, NOW() - $5::interval)`,
			jobType, status, retries, runAgo, updatedAgo)
		require.NoError(t, err)
	}
	read := func() map[string]*queueState {
		t.Helper()
		states, err := readQueueState(ctx, tx)
		require.NoError(t, err)
		require.Len(t, states, len(queueJobTypes))
		return states
	}
	require.Equal(t, queueState{}, *read()[verify])

	add(verify, "PENDING", 0, 10*time.Minute, 10*time.Minute)
	add(verify, "PENDING", 0, time.Minute, time.Minute)
	add(verify, "PENDING", 2, -time.Minute, 0) // waits for its next try
	add(verify, "PROCESSING", 0, time.Minute, time.Minute)
	add(verify, "PROCESSING", 0, time.Hour, time.Hour)
	add(verify, "PROCESSING", 0, 72*time.Hour, 72*time.Hour)
	add(verify, "COMPLETED", 0, time.Minute, time.Minute)
	add(verify, "COMPLETED", 0, time.Hour, time.Hour)
	add(verify, "FAILED", 4, 5*time.Minute, 5*time.Minute)
	add(verify, "FAILED", 4, 48*time.Hour, 48*time.Hour)
	add(recheck, "PENDING", 0, -3*time.Minute, 0) // scheduled for later
	add("SEND_SOMETHING_NEW", "FAILED", 4, time.Minute, time.Minute)
	add("SOMETHING_NEW", "PENDING", 0, 2*time.Minute, 2*time.Minute)
	add("SOMETHING_ELSE", "PENDING", 0, time.Minute, time.Minute)

	states := read()
	require.InDelta(t, 600, states[verify].oldestDue, 1)
	states[verify].oldestDue = 0
	require.Equal(t, queueState{due: 2, retrying: 1, processing: 1, stuckUnderDay: 1, stuckOverDay: 1,
		completedLast15Minutes: 1, failedLast15Minutes: 1}, *states[verify])
	require.Equal(t, queueState{}, *states[recheck])
	require.Equal(t, 1.0, states[otherEmailJob].failedLast15Minutes)
	require.Equal(t, 2.0, states[otherJob].due)
	require.InDelta(t, 120, states[otherJob].oldestDue, 1)
}

// The refresh must be read-only, give up on a locked table and leave the job pool alone.
func TestJobQueueStateCannotHoldUpJobs(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	config := pool.Config().ConnConfig
	require.NoError(t, monitoring.ReadState(ctx, config, refreshQueueState))

	lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
	require.NoError(t, err)
	defer func() { _ = lock.Rollback(ctx) }()
	_, err = lock.Exec(ctx, `LOCK TABLE giki_wallet.jobs IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	acquired := pool.Stat().AcquireCount()
	start := time.Now()
	require.Error(t, monitoring.ReadState(ctx, config, refreshQueueState))
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, acquired, pool.Stat().AcquireCount())
}
