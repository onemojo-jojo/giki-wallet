package worker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestRunLeaseRenewalCancelsOnNilRows(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)
	w.instanceID = "renewal-test-" + uuid.NewString()
	w.leaseRenewInterval = 5 * time.Millisecond

	jobCtx, cancelJob := context.WithCancel(context.Background())
	leaseStop := make(chan struct{})

	id := createReadyJob(t, w.q, "renew-cancel-")
	_ = fetchNextJobExpectID(t, w.q, w.instanceID, id)

	_, err := pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs SET locked_until = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)
	_, err = w.q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)

	renewalDone := make(chan struct{})
	go func() {
		w.runLeaseRenewal(jobCtx, id, cancelJob, leaseStop)
		close(renewalDone)
	}()

	require.Eventually(t, func() bool {
		return jobCtx.Err() != nil
	}, time.Second, 2*time.Millisecond, "zero-row renewal must cancel job context")

	select {
	case <-renewalDone:
	case <-time.After(time.Second):
		t.Fatal("renewal loop did not exit after ownership loss")
	}
}

func TestRunLeaseRenewalRenewsActiveLease(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)
	w.instanceID = "renewal-ok-" + uuid.NewString()
	w.leaseRenewInterval = 5 * time.Millisecond

	id := createReadyJob(t, w.q, "renew-ok-")
	_ = fetchNextJobExpectID(t, w.q, w.instanceID, id)

	var before time.Time
	err := pool.QueryRow(context.Background(), `
		SELECT locked_until FROM giki_wallet.jobs WHERE id = $1`, id).Scan(&before)
	require.NoError(t, err)

	jobCtx, cancelJob := context.WithCancel(context.Background())
	defer cancelJob()
	leaseStop := make(chan struct{})
	defer close(leaseStop)

	renewalDone := make(chan struct{})
	go func() {
		w.runLeaseRenewal(jobCtx, id, cancelJob, leaseStop)
		close(renewalDone)
	}()

	require.Eventually(t, func() bool {
		var after time.Time
		qerr := pool.QueryRow(context.Background(), `
			SELECT locked_until FROM giki_wallet.jobs WHERE id = $1`, id).Scan(&after)
		return qerr == nil && after.After(before)
	}, time.Second, 2*time.Millisecond, "renewal must extend locked_until")

	cancelJob()
	select {
	case <-renewalDone:
	case <-time.After(time.Second):
		t.Fatal("renewal loop did not exit after context cancellation")
	}
}