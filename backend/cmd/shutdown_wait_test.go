package main

import (
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/transport"
	"github.com/stretchr/testify/require"
)

func TestWaitCleanupWorkerExitCompletesWhenWorkerStops(t *testing.T) {
	done := make(chan struct{})
	close(done)
	require.NoError(t, waitCleanupWorkerExit(done, time.Second))
}

func TestWaitCleanupWorkerExitReturnsTimeoutWhileWorkerActive(t *testing.T) {
	done := make(chan struct{})
	err := waitCleanupWorkerExit(done, 50*time.Millisecond)
	require.Error(t, err)
	require.Equal(t, transport.ErrCleanupDrainTimeout, err)
}

func TestGracefulShutdownDoesNotClosePoolUntilCleanupExits(t *testing.T) {
	cleanupDone := make(chan struct{})
	release := make(chan struct{})

	go func() {
		<-release
		close(cleanupDone)
	}()

	poolClosed := false
	err := waitCleanupWorkerExit(cleanupDone, 50*time.Millisecond)
	require.Equal(t, transport.ErrCleanupDrainTimeout, err)
	require.False(t, poolClosed, "main must os.Exit before pool.Close when cleanup is still active")

	close(release)
	require.NoError(t, waitCleanupWorkerExit(cleanupDone, time.Second))
	poolClosed = true
	require.True(t, poolClosed, "pool may close only after cleanup worker has exited")
}