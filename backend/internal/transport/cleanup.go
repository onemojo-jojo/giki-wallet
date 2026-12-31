package transport

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	expiredHoldsQueryTimeout = 30 * time.Second
	holdCleanupTimeout       = 30 * time.Second // per hold, so one blocked hold cannot stall the rest
)

// CleanupExpiredHolds runs periodically to reclaim seats from expired holds
// It processes each hold in a separate transaction to ensure resilience - one failure won't block others
func CleanupExpiredHolds(dbPool *pgxpool.Pool, q *transport_db.Queries) {
	ctx := context.Background()

	// Get list of expired holds (no transaction yet - just a query)
	listCtx, cancelList := context.WithTimeout(ctx, expiredHoldsQueryTimeout)
	expiredHolds, err := q.GetExpiredHolds(listCtx)
	cancelList()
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
	ctx, cancel := context.WithTimeout(ctx, holdCleanupTimeout)
	defer cancel()

	return common.WithTransaction(ctx, dbPool, func(tx pgx.Tx) error {
		qtx := q.WithTx(tx)

		// Lock the trip before the hold, the same order as ConfirmBatch and CancelTrip.
		if _, err := qtx.GetTripForUpdate(ctx, tripID); err != nil {
			if err == pgx.ErrNoRows {
				return nil
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		if _, err := qtx.GetHoldForUpdate(ctx, holdID); err != nil {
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

		return nil
	})
}

// StartCleanupWorker starts a background goroutine that runs cleanup periodically
func StartCleanupWorker(dbPool *pgxpool.Pool, interval time.Duration) {
	q := transport_db.New(dbPool)

	ticker := time.NewTicker(interval)
	go func() {
		for range ticker.C {
			CleanupExpiredHolds(dbPool, q)
		}
	}()
}
