package transport

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestCleanupWorkerExitsOnCancellation(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithCancel(context.Background())
	done := StartCleanupWorker(ctx, pool, time.Hour)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup worker did not stop after context cancellation")
	}
}

func TestCleanupWorkerWaitsForActiveCycleOnCancel(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	cycleStarted := make(chan struct{})
	releaseCycle := make(chan struct{})
	var cycleOnce sync.Once
	testCleanupHold = func(context.Context) {
		cycleOnce.Do(func() { close(cycleStarted) })
		<-releaseCycle
	}
	t.Cleanup(func() { testCleanupHold = nil })

	ctx, cancel := context.WithCancel(context.Background())
	done := StartCleanupWorker(ctx, pool, 10*time.Millisecond)

	require.Eventually(t, func() bool {
		select {
		case <-cycleStarted:
			return true
		default:
			return false
		}
	}, 2*time.Second, 5*time.Millisecond, "cleanup cycle did not start")

	cancel()

	exitedEarly := make(chan struct{})
	go func() {
		<-done
		close(exitedEarly)
	}()

	select {
	case <-exitedEarly:
		t.Fatal("cleanup worker exited before active cycle finished")
	default:
	}

	close(releaseCycle)

	select {
	case <-exitedEarly:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup worker did not exit after cycle finished")
	}
}