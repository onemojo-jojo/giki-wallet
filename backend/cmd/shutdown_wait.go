package main

import (
	"context"
	"time"

	"github.com/hash-walker/giki-wallet/internal/transport"
)

// waitCleanupWorkerExit blocks until cleanupDone is closed or the budget elapses.
func waitCleanupWorkerExit(cleanupDone <-chan struct{}, budget time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()

	select {
	case <-cleanupDone:
		return nil
	case <-ctx.Done():
		return transport.ErrCleanupDrainTimeout
	}
}