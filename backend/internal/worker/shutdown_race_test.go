package worker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestShutdownJoinsJobLoopsBeforeInflightWait(t *testing.T) {
	w := &JobWorker{instanceID: uuid.NewString()}

	var phases []ShutdownPhase
	w.onShutdownPhase = func(p ShutdownPhase) {
		phases = append(phases, p)
	}

	releasePoll := make(chan struct{})
	w.jobLoops.Add(1)
	go func() {
		defer w.jobLoops.Done()
		w.inflight.Add(1)
		<-releasePoll
		w.inflight.Done()
	}()

	errCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		errCh <- w.Shutdown(ctx)
	}()

	require.Eventually(t, func() bool {
		return len(phases) == 1 && phases[0] == ShutdownPhaseJobLoopsWait
	}, time.Second, 5*time.Millisecond, "shutdown must block on job loops before waiting on inflight")

	close(releasePoll)
	require.NoError(t, <-errCh)
	require.Equal(t, []ShutdownPhase{
		ShutdownPhaseJobLoopsWait,
		ShutdownPhaseInflightWait,
		ShutdownPhaseStatusLoopWait,
		ShutdownPhaseComplete,
	}, phases)
}

func TestShutdownBlocksWhileFetchBarrierHeld(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)

	fetchReached := make(chan struct{})
	releaseFetch := make(chan struct{})
	w.testBeforeFetch = func() {
		close(fetchReached)
		<-releaseFetch
	}

	go w.processNextJob(context.Background())
	<-fetchReached

	shutdownDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownDone <- w.Shutdown(ctx)
	}()

	select {
	case err := <-shutdownDone:
		t.Fatalf("shutdown completed before fetch barrier released: %v", err)
	default:
	}

	close(releaseFetch)
	require.NoError(t, <-shutdownDone)
}

func TestClaimedJobReleasedWhenDrainingAfterFetch(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)

	id := insertPendingJob(t, w.q, "SEND_ACCOUNT_CREATED_EMAIL", map[string]string{"email": "release@example.com"})

	beforeFetch := make(chan struct{})
	releaseFetch := make(chan struct{})
	w.testBeforeFetch = func() {
		close(beforeFetch)
		<-releaseFetch
	}

	go w.processNextJob(context.Background())
	<-beforeFetch
	w.StartDraining()
	close(releaseFetch)

	require.Eventually(t, func() bool {
		return jobStatus(t, pool, id) == "PENDING"
	}, 5*time.Second, 20*time.Millisecond)
}