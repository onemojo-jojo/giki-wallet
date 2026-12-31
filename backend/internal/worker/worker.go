package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/hash-walker/giki-wallet/internal/mailer"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	worker "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type JobWorker struct {
	q             *worker.Queries
	dbPool        *pgxpool.Pool
	mailer        *mailer.GraphSender
	lastHeartbeat time.Time
	reconcileFunc func(ctx context.Context, txnRefNo string, attempt int) error
	staleFetcher  func(ctx context.Context) []string

	timeLimit func(jobType string) time.Duration
	loops     sync.WaitGroup
	// Running jobs use jobsCtx, not the context of the loops, so a shutdown can let them finish.
	jobsCtx    context.Context
	cancelJobs context.CancelCauseFunc
}

func NewWorker(dbPool *pgxpool.Pool, mailer *mailer.GraphSender) *JobWorker {
	jobsCtx, cancelJobs := context.WithCancelCause(context.Background())
	return &JobWorker{
		q:             worker.New(dbPool),
		dbPool:        dbPool,
		mailer:        mailer,
		lastHeartbeat: time.Now(),
		timeLimit:     jobTimeLimit,
		jobsCtx:       jobsCtx,
		cancelJobs:    cancelJobs,
	}
}

// SetReconciler wires the payment reconciliation callback to avoid circular imports.
func (w *JobWorker) SetReconciler(fn func(ctx context.Context, txnRefNo string, attempt int) error) {
	w.reconcileFunc = fn
}

// SetStaleFetcher wires a function that returns TxnRefNo strings for stale pending transactions.
func (w *JobWorker) SetStaleFetcher(fn func(ctx context.Context) []string) {
	w.staleFetcher = fn
}

func (w *JobWorker) Enqueue(ctx context.Context, jobType string, payload interface{}) error {
	return w.EnqueueIn(ctx, jobType, payload, 0)
}

func (w *JobWorker) EnqueueIn(ctx context.Context, jobType string, payload interface{}, delay time.Duration) error {
	return enqueue(ctx, w.q, jobType, payload, delay)
}

// EnqueueTx adds the job in the caller's transaction, so that it exists only if that commits.
func (w *JobWorker) EnqueueTx(ctx context.Context, tx pgx.Tx, jobType string, payload interface{}) error {
	return enqueue(ctx, w.q.WithTx(tx), jobType, payload, 0)
}

func enqueue(ctx context.Context, q *worker.Queries, jobType string, payload interface{}, delay time.Duration) error {
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal job payload: %w", err)
	}

	runAt := time.Now().Add(delay)

	_, err = q.CreateJob(ctx, worker.CreateJobParams{
		JobType: jobType,
		Payload: jsonBytes,
		RunAt:   runAt,
	})

	if err != nil {
		return fmt.Errorf("failed to enqueue job: %w", err)
	}

	return nil
}

// StartJobTicker starts the workers and returns. They stop claiming jobs when ctx ends.
func (w *JobWorker) StartJobTicker(ctx context.Context, workerCount int) {
	for i := range workerCount {
		w.loops.Add(1)
		go func(workerID int) {
			defer w.loops.Done()
			time.Sleep(time.Duration(workerID*100) * time.Millisecond)
			ticker := time.NewTicker(200 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					w.processNextJob(ctx)
				}
			}
		}(i)
	}
}

// StartStatusTicker starts the periodic maintenance and returns. It stops when ctx ends.
func (w *JobWorker) StartStatusTicker(ctx context.Context) {
	w.loops.Add(1)
	go func() {
		defer w.loops.Done()
		w.runStatusTicker(ctx)
	}()
}

func (w *JobWorker) runStatusTicker(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	pruneTicker := time.NewTicker(1 * time.Hour)
	reconcileTicker := time.NewTicker(3 * time.Minute)
	defer ticker.Stop()
	defer pruneTicker.Stop()
	defer reconcileTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.lastHeartbeat = time.Now()
			if err := w.q.AutoOpenTrips(ctx); err != nil {
				middleware.LogAppError(err, "Error opening trips")
			}

			if err := w.q.AutoCloseTrips(ctx); err != nil {
				middleware.LogAppError(err, "Error closing trips")
			}
			w.recoverStaleJobs(ctx)
		case <-pruneTicker.C:
			// Cleanup old data to maintain DB scale
			if err := w.q.PruneCompletedJobs(ctx); err != nil {
				middleware.LogAppError(err, "Error pruning jobs")
			}
			if err := w.q.PruneFailedJobs(ctx); err != nil {
				middleware.LogAppError(err, "Error pruning failed jobs")
			}
			if err := w.q.PruneExpiredTokens(ctx); err != nil {
				middleware.LogAppError(err, "Error pruning access tokens")
			}
			if err := w.q.PruneExpiredRefreshTokens(ctx); err != nil {
				middleware.LogAppError(err, "Error pruning refresh tokens")
			}
		case <-reconcileTicker.C:
			w.runReconciliationSweep(ctx)
		}
	}
}

func (w *JobWorker) runReconciliationSweep(ctx context.Context) {
	if w.reconcileFunc == nil || w.staleFetcher == nil {
		// Not wired yet — skip.
		return
	}

	stale := w.staleFetcher(ctx)
	if len(stale) == 0 {
		return
	}

	log.Printf("[reconciliation] Found %d stale pending transaction(s) — enqueuing jobs", len(stale))

	for _, txnRefNo := range stale {
		payload := ReconcilePaymentPayload{
			TxnRefNo: txnRefNo,
			Attempt:  1,
		}
		if err := w.Enqueue(ctx, reconcilePaymentJob, payload); err != nil {
			middleware.LogAppError(err, "[reconciliation] Failed to enqueue job for "+txnRefNo)
		} else {
			log.Printf("[reconciliation] Enqueued RECONCILE_PAYMENT for %s", txnRefNo)
		}
	}
}

func (w *JobWorker) processNextJob(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	job, err := w.claimJob(ctx)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			middleware.LogAppError(err, "Error fetching next job")
			// Workers poll every 200ms: do not flood the log while the database is down.
			select {
			case <-ctx.Done():
			case <-time.After(fetchErrorPause):
			}
		}
		return
	}
	if ctx.Err() != nil {
		w.releaseJob(job)
		return
	}
	w.finishJob(job, w.runJob(job))
}

// runJob runs the job's handler within its time limit.
func (w *JobWorker) runJob(job worker.GikiWalletJob) error {
	ctx, cancel := context.WithTimeoutCause(w.jobsCtx, w.timeLimit(job.JobType), errJobTimeLimit)
	defer cancel()

	err := w.handleJob(ctx, job)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	return err
}

func (w *JobWorker) handleJob(ctx context.Context, job worker.GikiWalletJob) error {
	switch job.JobType {
	case "SEND_STUDENT_VERIFY_EMAIL":
		return w.handleStudentVerification(ctx, job.Payload)
	case "SEND_EMPLOYEE_WAIT_EMAIL":
		return w.handleEmployeeWait(ctx, job.Payload)
	case "SEND_EMPLOYEE_APPROVED_EMAIL":
		return w.handleEmployeeApproved(ctx, job.Payload)
	case "SEND_EMPLOYEE_REJECTED_EMAIL":
		return w.handleEmployeeRejected(ctx, job.Payload)
	case "SEND_TICKET_CONFIRMATION":
		return w.handleTicketConfirmation(ctx, job.Payload)
	case "SEND_TICKET_CANCELLED":
		return w.handleTicketCancelled(ctx, job.Payload)
	case "SEND_ACCOUNT_CREATED_EMAIL":
		return w.handleAccountCreated(ctx, job.Payload)
	case "SEND_PASSWORD_RESET_EMAIL":
		return w.handlePasswordReset(ctx, job.Payload)
	case reconcilePaymentJob:
		return w.handlePaymentReconciliation(ctx, job.Payload)
	default:
		log.Printf("Unknown job type: %s", job.JobType)
		return fmt.Errorf("unknown job type")
	}
}

func (w *JobWorker) handlePaymentReconciliation(ctx context.Context, payload json.RawMessage) error {
	var data ReconcilePaymentPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return fmt.Errorf("failed to unmarshal reconcile payload: %w", err)
	}

	if w.reconcileFunc == nil {
		return fmt.Errorf("reconcile function not set")
	}

	log.Printf("[reconciliation] Processing RECONCILE_PAYMENT for %s (attempt %d)", data.TxnRefNo, data.Attempt)
	return w.reconcileFunc(ctx, data.TxnRefNo, data.Attempt)
}

func (w *JobWorker) handleStudentVerification(ctx context.Context, payload json.RawMessage) error {

	var data StudentVerifyPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Verify your GIKI Account", "verify.html", data)
}

func (w *JobWorker) handleEmployeeWait(ctx context.Context, payload json.RawMessage) error {
	var data EmployeeWaitPayload

	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Application Received", "pending.html", data)
}

func (w *JobWorker) handleEmployeeApproved(ctx context.Context, payload json.RawMessage) error {
	var data EmployeeApprovedPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Account Approved!", "employee_approved.html", data)
}

func (w *JobWorker) handleEmployeeRejected(ctx context.Context, payload json.RawMessage) error {
	var data EmployeeWaitPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Application Status", "rejected.html", data)
}

func (w *JobWorker) handleTicketConfirmation(ctx context.Context, payload json.RawMessage) error {
	var data TicketConfirmedPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Booking Confirmation", "ticket_confirmed.html", data)
}

func (w *JobWorker) handleTicketCancelled(ctx context.Context, payload json.RawMessage) error {
	var data TicketCancelledPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Trip Cancellation Notice", "ticket_cancelled.html", data)
}

func (w *JobWorker) handleAccountCreated(ctx context.Context, payload json.RawMessage) error {
	var data AccountCreatedPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Welcome to GIKI Transport", "account_created.html", data)
}

func (w *JobWorker) handlePasswordReset(ctx context.Context, payload json.RawMessage) error {
	var data PasswordResetPayload
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}

	return w.mailer.SendTemplate(ctx, data.Email, "Reset Your GIKI Password", "reset_password.html", data)
}
func (w *JobWorker) GetStatus(ctx context.Context) (map[string]interface{}, error) {
	stats, err := w.q.GetJobStats(ctx)
	if err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"last_heartbeat": w.lastHeartbeat,
		"is_alive":       time.Since(w.lastHeartbeat) < 5*time.Minute,
		"stats":          stats,
	}, nil
}
