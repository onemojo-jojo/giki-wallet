package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/mailer"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	worker "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

type JobWorker struct {
	q             *worker.Queries
	dbPool        *pgxpool.Pool
	mailer        *mailer.GraphSender
	lastHeartbeat time.Time
	reconcileFunc func(ctx context.Context, txnRefNo string, attempt int) error
	staleFetcher  func(ctx context.Context) []string
	instanceID    string
	draining      atomic.Bool
	inflight      sync.WaitGroup
	jobLoops      sync.WaitGroup
	statusLoop    sync.WaitGroup

	// leaseRenewInterval overrides jobLeaseRenewInterval when > 0 (same-package tests only).
	leaseRenewInterval time.Duration

	// Test hooks (same package tests only).
	testBeforeFetch func()
	onShutdownPhase func(ShutdownPhase)
}

func NewWorker(dbPool *pgxpool.Pool, mailer *mailer.GraphSender) *JobWorker {
	return &JobWorker{
		q:             worker.New(dbPool),
		dbPool:        dbPool,
		mailer:        mailer,
		lastHeartbeat: time.Now(),
		instanceID:    uuid.NewString(),
	}
}

func (w *JobWorker) InstanceID() string {
	return w.instanceID
}

// StartDraining prevents new job claims while existing handlers finish.
func (w *JobWorker) StartDraining() {
	w.draining.Store(true)
}

func (w *JobWorker) SetReconciler(fn func(ctx context.Context, txnRefNo string, attempt int) error) {
	w.reconcileFunc = fn
}

func (w *JobWorker) SetStaleFetcher(fn func(ctx context.Context) []string) {
	w.staleFetcher = fn
}

func (w *JobWorker) Enqueue(ctx context.Context, jobType string, payload interface{}) error {
	return w.EnqueueIn(ctx, jobType, payload, 0)
}

func (w *JobWorker) EnqueueIn(ctx context.Context, jobType string, payload interface{}, delay time.Duration) error {
	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal job payload: %w", err)
	}

	runAt := time.Now().Add(delay)

	_, err = w.q.CreateJob(ctx, worker.CreateJobParams{
		JobType: jobType,
		Payload: jsonBytes,
		RunAt:   runAt,
	})

	if err != nil {
		return fmt.Errorf("failed to enqueue job: %w", err)
	}

	return nil
}

func (w *JobWorker) StartJobTicker(ctx context.Context, workerCount int) {
	for i := range workerCount {
		w.jobLoops.Add(1)
		go func(workerID int) {
			defer w.jobLoops.Done()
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

func (w *JobWorker) StartStatusTicker(ctx context.Context) {
	w.statusLoop.Add(1)
	go func() {
		defer w.statusLoop.Done()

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

				reclaimed, err := w.q.ReclaimStaleProcessingJobs(ctx)
				if err != nil {
					middleware.LogAppError(err, "Error reclaiming stale processing jobs")
				} else if len(reclaimed) > 0 {
					log.Printf("[worker] Reclaimed %d stale PROCESSING job(s) back to PENDING", len(reclaimed))
				}
			case <-pruneTicker.C:
				if err := w.q.PruneCompletedJobs(ctx); err != nil {
					middleware.LogAppError(err, "Error pruning jobs")
				}
				if err := w.q.PruneFailedJobs(ctx); err != nil {
					middleware.LogAppError(err, "Error pruning failed jobs")
				}
				if err := w.q.PruneExpiredTokens(ctx); err != nil {
					middleware.LogAppError(err, "Error pruning tokens")
				}
			case <-reconcileTicker.C:
				w.runReconciliationSweep(ctx)
			}
		}
	}()
}

func (w *JobWorker) runReconciliationSweep(ctx context.Context) {
	if w.reconcileFunc == nil || w.staleFetcher == nil {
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
		if err := w.Enqueue(ctx, "RECONCILE_PAYMENT", payload); err != nil {
			middleware.LogAppError(err, "[reconciliation] Failed to enqueue job for "+txnRefNo)
		} else {
			log.Printf("[reconciliation] Enqueued RECONCILE_PAYMENT for %s", txnRefNo)
		}
	}
}

// Shutdown stops poll loops before waiting on in-flight claim/handler work.
// It never requeues active jobs. Returns ErrShutdownDrainTimeout on deadline.
func (w *JobWorker) Shutdown(ctx context.Context) error {
	w.StartDraining()

	if err := w.waitGroupWithContext(ctx, &w.jobLoops, ShutdownPhaseJobLoopsWait); err != nil {
		log.Printf("[worker] job poller shutdown did not finish before deadline")
		return err
	}

	if err := w.waitGroupWithContext(ctx, &w.inflight, ShutdownPhaseInflightWait); err != nil {
		log.Printf("[worker] shutdown drain deadline exceeded with handlers still active (worker %s); leases remain for recovery after process exit", w.instanceID)
		return fmt.Errorf("%w: worker %s", ErrShutdownDrainTimeout, w.instanceID)
	}

	if err := w.waitGroupWithContext(ctx, &w.statusLoop, ShutdownPhaseStatusLoopWait); err != nil {
		log.Printf("[worker] status ticker did not finish before deadline")
		return err
	}

	if w.onShutdownPhase != nil {
		w.onShutdownPhase(ShutdownPhaseComplete)
	}
	return nil
}

func (w *JobWorker) waitGroupWithContext(ctx context.Context, wg *sync.WaitGroup, phase ShutdownPhase) error {
	if w.onShutdownPhase != nil {
		w.onShutdownPhase(phase)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %s", ErrShutdownDrainTimeout, phase)
	}
}

func (w *JobWorker) processNextJob(ctx context.Context) {
	// Register before any claim so shutdown cannot pass inflight.Wait while a claim is in progress.
	w.inflight.Add(1)
	defer w.inflight.Done()

	if w.draining.Load() || ctx.Err() != nil {
		return
	}

	if w.testBeforeFetch != nil {
		w.testBeforeFetch()
	}

	job, err := w.q.FetchNextJob(ctx, w.lockedBy())
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return
		}
		middleware.LogAppError(err, "Error fetching next job")
		return
	}

	if w.draining.Load() || ctx.Err() != nil {
		w.releaseOwnedJob(job.ID)
		return
	}

	jobCtx, cancelJob := context.WithCancel(ctx)
	defer cancelJob()

	leaseStop := make(chan struct{})
	defer close(leaseStop)
	go w.runLeaseRenewal(jobCtx, job.ID, cancelJob, leaseStop)

	var processErr error

	switch job.JobType {
	case "SEND_STUDENT_VERIFY_EMAIL":
		processErr = w.handleStudentVerification(jobCtx, job.Payload)
	case "SEND_EMPLOYEE_WAIT_EMAIL":
		processErr = w.handleEmployeeWait(jobCtx, job.Payload)
	case "SEND_EMPLOYEE_APPROVED_EMAIL":
		processErr = w.handleEmployeeApproved(jobCtx, job.Payload)
	case "SEND_EMPLOYEE_REJECTED_EMAIL":
		processErr = w.handleEmployeeRejected(jobCtx, job.Payload)
	case "SEND_TICKET_CONFIRMATION":
		processErr = w.handleTicketConfirmation(jobCtx, job.Payload)
	case "SEND_TICKET_CANCELLED":
		processErr = w.handleTicketCancelled(jobCtx, job.Payload)
	case "SEND_ACCOUNT_CREATED_EMAIL":
		processErr = w.handleAccountCreated(jobCtx, job.Payload)
	case "SEND_PASSWORD_RESET_EMAIL":
		processErr = w.handlePasswordReset(jobCtx, job.Payload)
	case "RECONCILE_PAYMENT":
		processErr = w.handlePaymentReconciliation(jobCtx, job.Payload)
	default:
		log.Printf("Unknown job type: %s", job.JobType)
		processErr = fmt.Errorf("unknown job type")
	}

	if processErr != nil {
		if errors.Is(processErr, context.Canceled) || errors.Is(processErr, ErrJobOwnershipLost) {
			return
		}
		if failErr := w.failOwnedJob(job.ID, common.StringToText(processErr.Error())); failErr != nil {
			if !errors.Is(failErr, ErrJobOwnershipLost) {
				middleware.LogAppError(failErr, fmt.Sprintf("Error failing job %s", job.ID))
			}
		}
		return
	}

	if completeErr := w.completeOwnedJob(job.ID); completeErr != nil {
		if !errors.Is(completeErr, ErrJobOwnershipLost) {
			middleware.LogAppError(completeErr, fmt.Sprintf("Error completing job %s", job.ID))
		}
	}
}

func (w *JobWorker) lockedBy() pgtype.Text {
	return common.StringToText(w.instanceID)
}

func (w *JobWorker) leaseRenewTickInterval() time.Duration {
	if w.leaseRenewInterval > 0 {
		return w.leaseRenewInterval
	}
	return jobLeaseRenewInterval
}

func (w *JobWorker) runLeaseRenewal(ctx context.Context, jobID uuid.UUID, cancelJob context.CancelFunc, stop <-chan struct{}) {
	ticker := time.NewTicker(w.leaseRenewTickInterval())
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			rows, err := w.q.RenewJobLease(renewCtx, worker.RenewJobLeaseParams{
				ID:       jobID,
				LockedBy: w.lockedBy(),
			})
			cancel()
			if err != nil {
				middleware.LogAppError(err, fmt.Sprintf("Error renewing lease for job %s", jobID))
				cancelJob()
				return
			}
			if rows == 0 {
				w.logOwnershipLoss(jobID, "renew")
				cancelJob()
				return
			}
		}
	}
}

func (w *JobWorker) handlePaymentReconciliation(ctx context.Context, payload json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}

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