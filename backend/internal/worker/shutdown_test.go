package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestShutdownWaitsForInFlightJobs(t *testing.T) {
	w := &JobWorker{
		instanceID: uuid.NewString(),
	}
	w.inflight.Add(1)
	done := make(chan struct{})
	go func() {
		defer w.inflight.Done()
		time.Sleep(200 * time.Millisecond)
		close(done)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, w.Shutdown(ctx))

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("in-flight work was not awaited")
	}
}

func TestShutdownReturnsErrorWhenDrainTimesOut(t *testing.T) {
	w := &JobWorker{
		instanceID: uuid.NewString(),
	}
	w.inflight.Add(1)
	go func() {
		defer w.inflight.Done()
		time.Sleep(2 * time.Second)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	err := w.Shutdown(ctx)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrShutdownDrainTimeout))
}

func TestStartDrainingPreventsClaimRegistrationRace(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)
	w.StartDraining()

	id := insertPendingJob(t, w.q, "SEND_ACCOUNT_CREATED_EMAIL", map[string]string{"email": "drain@example.com"})
	w.processNextJob(context.Background())
	require.Equal(t, "PENDING", jobStatus(t, pool, id))
}