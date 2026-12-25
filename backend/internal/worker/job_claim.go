package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	worker "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
)

const reconcilePaymentJob = "RECONCILE_PAYMENT"

const (
	// An email makes up to two Microsoft requests (sign-in and send) of at most 30s each.
	emailTimeLimit = 75 * time.Second
	// A payment recheck makes one JazzCash request of at most 45s, then updates the wallet.
	reconcileTimeLimit = 90 * time.Second
	// jobQueryTimeout bounds claiming a job and saving its result.
	jobQueryTimeout = 5 * time.Second
	// staleJobAfter must exceed the longest time limit plus both queries: a job that has been
	// PROCESSING for longer has no live worker. The rest is margin for cleanup.
	staleJobAfter = 5 * time.Minute

	fetchErrorPause = 5 * time.Second
	// interruptedJobGrace is how long Shutdown waits for cancelled jobs to save their result.
	interruptedJobGrace = 2 * time.Second
)

var (
	errJobTimeLimit = errors.New("job exceeded its time limit")
	errShutdown     = errors.New("job interrupted by shutdown")
)

func jobTimeLimit(jobType string) time.Duration {
	if jobType == reconcilePaymentJob {
		return reconcileTimeLimit
	}
	return emailTimeLimit
}

// claimJob ignores the end of ctx: a claim cut off halfway could be committed unnoticed.
func (w *JobWorker) claimJob(ctx context.Context) (worker.GikiWalletJob, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jobQueryTimeout)
	defer cancel()
	return w.q.FetchNextJob(ctx)
}

// finishJob saves the result of a claimed job. It does nothing if the claim was lost.
func (w *JobWorker) finishJob(job worker.GikiWalletJob, processErr error) {
	// Not the job's own context, which may have ended.
	ctx, cancel := context.WithTimeout(context.Background(), jobQueryTimeout)
	defer cancel()

	if processErr != nil {
		rows, err := w.q.FailJob(ctx, worker.FailJobParams{
			ID:        job.ID,
			ClaimedAt: job.UpdatedAt,
			LastError: common.StringToText(processErr.Error()),
		})
		logClaimUpdate("fail", job.ID, rows, err)
		return
	}
	rows, err := w.q.CompleteJob(ctx, worker.CompleteJobParams{ID: job.ID, ClaimedAt: job.UpdatedAt})
	logClaimUpdate("complete", job.ID, rows, err)
}

// releaseJob gives back a claimed job that was not started.
func (w *JobWorker) releaseJob(job worker.GikiWalletJob) {
	ctx, cancel := context.WithTimeout(context.Background(), jobQueryTimeout)
	defer cancel()
	rows, err := w.q.ReleaseJob(ctx, worker.ReleaseJobParams{ID: job.ID, ClaimedAt: job.UpdatedAt})
	logClaimUpdate("release", job.ID, rows, err)
}

func logClaimUpdate(action string, id uuid.UUID, rows int64, err error) {
	if err != nil {
		middleware.LogAppError(err, fmt.Sprintf("Error saving job result (%s) for %s", action, id))
	} else if rows == 0 {
		log.Printf("[worker] could not %s job %s: it was recovered in the meantime", action, id)
	}
}

// recoverStaleJobs requeues jobs left in PROCESSING by a worker that died.
func (w *JobWorker) recoverStaleJobs(ctx context.Context) {
	jobs, err := w.q.RecoverStaleJobs(ctx, int32(staleJobAfter/time.Second))
	if err != nil {
		middleware.LogAppError(err, "Error recovering stale jobs")
		return
	}
	for _, job := range jobs {
		log.Printf("[worker] recovered stale %s job %s, now %s", job.JobType, job.ID, job.Status)
	}
}

// Shutdown waits for running jobs. End the context given to the Start methods first, so that
// no new job is claimed. Jobs still running when ctx ends are cancelled and get a moment to
// save that for a retry. Any that do not are recovered once they are stale.
func (w *JobWorker) Shutdown(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		w.loops.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}

	w.cancelJobs(errShutdown)
	select {
	case <-done:
		return nil
	case <-time.After(interruptedJobGrace):
		return errors.New("jobs are still running")
	}
}
