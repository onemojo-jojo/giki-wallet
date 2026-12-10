package worker

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	worker "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5/pgtype"
)

func (w *JobWorker) logOwnershipLoss(jobID uuid.UUID, operation string) {
	log.Printf("[worker] ownership lost for job %s during %s (worker %s)", jobID, operation, w.instanceID)
}

func (w *JobWorker) persistCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func (w *JobWorker) completeOwnedJob(jobID uuid.UUID) error {
	ctx, cancel := w.persistCtx()
	defer cancel()

	rows, err := w.q.CompleteJob(ctx, worker.CompleteJobParams{
		ID:       jobID,
		LockedBy: w.lockedBy(),
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		w.logOwnershipLoss(jobID, "complete")
		return ErrJobOwnershipLost
	}
	return nil
}

func (w *JobWorker) failOwnedJob(jobID uuid.UUID, lastError pgtype.Text) error {
	ctx, cancel := w.persistCtx()
	defer cancel()

	rows, err := w.q.FailJob(ctx, worker.FailJobParams{
		ID:        jobID,
		LockedBy:  w.lockedBy(),
		LastError: lastError,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		w.logOwnershipLoss(jobID, "fail")
		return ErrJobOwnershipLost
	}
	return nil
}

func (w *JobWorker) releaseOwnedJob(jobID uuid.UUID) {
	ctx, cancel := w.persistCtx()
	defer cancel()

	rows, err := w.q.ReleaseOwnedJob(ctx, worker.ReleaseOwnedJobParams{
		ID:       jobID,
		LockedBy: w.lockedBy(),
	})
	if err != nil {
		middleware.LogAppError(err, fmt.Sprintf("Error releasing unstarted job %s", jobID))
		return
	}
	if rows == 0 {
		w.logOwnershipLoss(jobID, "release")
	}
}