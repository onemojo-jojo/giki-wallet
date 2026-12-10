package transport

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// testCleanupHold is set by transport tests to block inside an active cleanup cycle.
var testCleanupHold func(context.Context)

// CleanupExpiredHolds runs periodically to reclaim seats from expired holds
// It processes each hold in a separate transaction to ensure resilience - one failure won't block others
func CleanupExpiredHolds(ctx context.Context, dbPool *pgxpool.Pool, q *transport_db.Queries) {
	if testCleanupHold != nil {
		testCleanupHold(ctx)
	}

	expiredHolds, err := q.GetExpiredHolds(ctx)
	if err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrDatabase, err), "cleanup-holds-get-expired")
		return
	}

	if len(expiredHolds) == 0 {
		return
	}

	successCount := 0
	for _, holdRef := range expiredHolds {
		if err := ctx.Err(); err != nil {
			return
		}
		if err := cleanupSingleHold(ctx, dbPool, q, holdRef.ID, holdRef.TripID); err != nil {
			middleware.LogAppError(err, fmt.Sprintf("cleanup-hold-failed-id-%s", holdRef.ID.String()))
			continue
		}
		successCount++
	}

	if successCount > 0 {
		fmt.Printf("[Cleanup] Reclaimed %d expired holds\n", successCount)
	}
}

// cleanupSingleHold processes a single expired hold in its own transaction
func cleanupSingleHold(ctx context.Context, dbPool *pgxpool.Pool, q *transport_db.Queries, holdID, tripID uuid.UUID) error {
	tx, err := dbPool.Begin(ctx)
	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	defer tx.Rollback(ctx)

	qtx := q.WithTx(tx)

	_, err = qtx.GetHoldForUpdate(ctx, holdID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	_, err = qtx.GetTripForUpdate(ctx, tripID)
	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	if err := qtx.IncrementTripSeat(ctx, tripID); err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	if err := qtx.DeleteHold(ctx, holdID); err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	return tx.Commit(ctx)
}

// StartCleanupWorker starts a background goroutine that runs cleanup periodically.
// The returned channel is closed after the worker goroutine exits due to ctx cancellation.
func StartCleanupWorker(ctx context.Context, dbPool *pgxpool.Pool, interval time.Duration) <-chan struct{} {
	q := transport_db.New(dbPool)
	done := make(chan struct{})

	ticker := time.NewTicker(interval)
	go func() {
		defer close(done)
		defer ticker.Stop()

		var active sync.WaitGroup

		for {
			select {
			case <-ctx.Done():
				active.Wait()
				return
			case <-ticker.C:
				active.Add(1)
				CleanupExpiredHolds(ctx, dbPool, q)
				active.Done()
			}
		}
	}()

	return done
}