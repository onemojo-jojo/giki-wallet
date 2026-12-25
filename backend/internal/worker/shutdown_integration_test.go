package worker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// startBlockedJob runs a real worker loop until its job waits for release or cancellation.
// The returned stop function ends the context of the loops, as SIGTERM does.
func startBlockedJob(t *testing.T) (pool *pgxpool.Pool, w *JobWorker, id uuid.UUID, release chan struct{}, stop context.CancelFunc) {
	t.Helper()
	pool = openWorkerTestPool(t)
	id = addJob(t, pool, reconcilePaymentJob, `{"txn_ref_no":"shutdown-test","attempt":1}`)
	w = NewWorker(pool, nil)
	started := make(chan struct{})
	release = make(chan struct{})
	w.SetReconciler(func(ctx context.Context, _ string, _ int) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	w.StartJobTicker(ctx, 1)
	w.StartStatusTicker(ctx)
	<-started
	return pool, w, id, release, stop
}

func TestShutdownLetsARunningJobFinish(t *testing.T) {
	pool, w, id, release, stop := startBlockedJob(t)
	stop()
	time.AfterFunc(300*time.Millisecond, func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(ctx))
	require.Equal(t, "COMPLETED", readJob(t, pool, id).Status)
}

func TestShutdownRequeuesAJobThatTakesTooLong(t *testing.T) {
	pool, w, id, _, stop := startBlockedJob(t)
	stop()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	require.NoError(t, w.Shutdown(ctx))
	job := readJob(t, pool, id)
	require.Equal(t, "PENDING", job.Status)
	require.EqualValues(t, 1, job.RetryCount, "it may have had an effect, so it counts as an attempt")
	require.Contains(t, job.LastError.String, errShutdown.Error())
}

func TestShutdownDoesNotWaitForeverForAStuckJob(t *testing.T) {
	pool := openWorkerTestPool(t)
	id := addJob(t, pool, reconcilePaymentJob, `{"txn_ref_no":"stuck-test","attempt":1}`)
	w := NewWorker(pool, nil)
	started, release := make(chan struct{}), make(chan struct{})
	w.SetReconciler(func(context.Context, string, int) error { close(started); <-release; return nil })
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	w.StartJobTicker(ctx, 1)
	<-started
	stop()

	require.Error(t, w.Shutdown(ctx))
	require.Equal(t, "PROCESSING", readJob(t, pool, id).Status, "left for stale job recovery")
	close(release)
	w.loops.Wait()
}

func TestNoJobIsClaimedAfterShutdownBegins(t *testing.T) {
	pool := openWorkerTestPool(t)
	id := addJob(t, pool, "TEST", "{}")
	ctx, stop := context.WithCancel(context.Background())
	stop()
	before := readJob(t, pool, id)
	NewWorker(pool, nil).processNextJob(ctx)
	require.Equal(t, before, readJob(t, pool, id))
}

// Shutdown begins while the claim is waiting for the database.
func TestJobClaimedDuringShutdownIsReleased(t *testing.T) {
	pool := openWorkerTestPool(t)
	id := addJob(t, pool, "TEST", "{}")
	before := readJob(t, pool, id)
	background := context.Background()
	lock, err := pool.Begin(background)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback(background) }()
	_, err = lock.Exec(background, `LOCK TABLE giki_wallet.jobs IN EXCLUSIVE MODE`)
	require.NoError(t, err)

	ctx, stop := context.WithCancel(background)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewWorker(pool, nil).processNextJob(ctx)
	}()
	require.Eventually(t, func() bool {
		var waiting bool
		err := pool.QueryRow(background, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE relation = 'giki_wallet.jobs'::regclass AND NOT granted)`).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)
	stop()
	require.NoError(t, lock.Rollback(background))
	<-done

	job := readJob(t, pool, id)
	require.Equal(t, "PENDING", job.Status)
	require.Zero(t, job.RetryCount)
	require.True(t, job.UpdatedAt.After(before.UpdatedAt), "the job was claimed and given back")
}
