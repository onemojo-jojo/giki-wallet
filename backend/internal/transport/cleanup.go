package transport

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CleanupExpiredHolds runs periodically to reclaim seats from expired holds
// It processes each hold in a separate transaction to ensure resilience - one failure won't block others
func CleanupExpiredHolds(ctx context.Context, dbPool *pgxpool.Pool, q *transport_db.Queries) {
	// Get list of expired holds (no transaction yet - just a query)
	expiredHolds, err := q.GetExpiredHolds(ctx)
	if err != nil {
		middleware.LogAppError(commonerrors.Wrap(commonerrors.ErrDatabase, err), "cleanup-holds-get-expired")
		return
	}

	if len(expiredHolds) == 0 {
		return // Nothing to do
	}

	// Process each hold in its own transaction
	successCount := 0
	for _, holdRef := range expiredHolds {
		if ctx.Err() != nil {
			break // Shutting down: the next run reclaims the rest
		}
		if err := cleanupSingleHold(ctx, dbPool, q, holdRef.ID, holdRef.TripID); err != nil {
			// Log error but continue processing other holds
			middleware.LogAppError(err, fmt.Sprintf("cleanup-hold-failed-id-%s", holdRef.ID.String()))
			continue
		}
		successCount++
	}

	if successCount > 0 {
		slog.Info("[Cleanup] Reclaimed expired holds", "count", successCount)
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

	// Lock the trip before the hold, the same order as ConfirmBatch and CancelTrip.
	_, err = qtx.GetTripForUpdate(ctx, tripID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	_, err = qtx.GetHoldForUpdate(ctx, holdID)
	if err != nil {
		if err == pgx.ErrNoRows {
			// Already released by ConfirmBatch, CancelTrip or the user.
			return nil
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	// Give seat back
	if err := qtx.IncrementTripSeat(ctx, tripID); err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	// Delete hold record
	if err := qtx.DeleteHold(ctx, holdID); err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	// Commit this individual transaction
	return tx.Commit(ctx)
}

// StartCleanupWorker starts a background goroutine that runs cleanup periodically until ctx
// ends. The returned channel is closed once the goroutine has stopped.
func StartCleanupWorker(ctx context.Context, dbPool *pgxpool.Pool, interval time.Duration) <-chan struct{} {
	q := transport_db.New(dbPool)
	done := make(chan struct{})

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				CleanupExpiredHolds(ctx, dbPool, q)
			}
		}
	}()
	return done
}
