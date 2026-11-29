package user

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/audit"
	authdb "github.com/hash-walker/giki-wallet/internal/auth/auth_db"
	"github.com/hash-walker/giki-wallet/internal/user/user_db"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"sync"
)

func TestRejectEmployeeIntegration(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	jobs := worker.NewWorker(pool, nil)
	svc := NewService(pool, jobs)

	t.Run("reject pending employee", func(t *testing.T) {
		adminID := insertRejectTestEmployee(t, ctx, pool, "pending-"+uuid.NewString()+"@giki.edu.pk", "03001111111", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, adminID) })
		result, err := svc.RejectEmployee(ctx, adminID)
		require.NoError(t, err)
		require.True(t, result.RejectionCommitted)
		require.Equal(t, NotificationStatusEnqueued, result.NotificationStatus)
		require.True(t, result.AccountDeleted || result.AccountRetained)
		require.False(t, result.AlreadyRejected)

		var count int
		err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.users WHERE id = $1`, adminID).Scan(&count)
		require.NoError(t, err)
		if result.AccountDeleted {
			require.Equal(t, 0, count)
			return
		}
		require.Equal(t, 1, count)
		var rejectedAt *time.Time
		err = pool.QueryRow(ctx, `SELECT rejected_at FROM giki_wallet.employee_profiles WHERE user_id = $1`, adminID).Scan(&rejectedAt)
		require.NoError(t, err)
		require.NotNil(t, rejectedAt)
	})

	t.Run("reject non-employee", func(t *testing.T) {
		studentID := insertRejectTestEmployee(t, ctx, pool, "student-"+uuid.NewString()+"@giki.edu.pk", "03002222222", "STUDENT", true, true)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, studentID) })
		_, err := svc.RejectEmployee(ctx, studentID)
		require.Error(t, err)
		require.Equal(t, ErrNotAnEmployee.Error(), err.Error())
	})

	t.Run("reject verified employee blocked", func(t *testing.T) {
		verifiedID := insertRejectTestEmployee(t, ctx, pool, "verified-"+uuid.NewString()+"@giki.edu.pk", "03003333333", "EMPLOYEE", true, true)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, verifiedID) })
		_, err := svc.RejectEmployee(ctx, verifiedID)
		require.Error(t, err)
		require.Equal(t, ErrAlreadyVerified.Error(), err.Error())
	})

	t.Run("case-insensitive role with lowercase employee stored", func(t *testing.T) {
		lowercaseID := insertRejectTestEmployee(t, ctx, pool, "lower-"+uuid.NewString()+"@giki.edu.pk", "03004444444", "employee", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, lowercaseID) })
		var storedType string
		err := pool.QueryRow(ctx, `SELECT user_type FROM giki_wallet.users WHERE id = $1`, lowercaseID).Scan(&storedType)
		require.NoError(t, err)
		require.Equal(t, "employee", storedType)

		result, err := svc.RejectEmployee(ctx, lowercaseID)
		require.NoError(t, err)
		require.True(t, result.RejectionCommitted)
		require.False(t, result.AlreadyRejected)
	})

	t.Run("idempotent reject no duplicate email job", func(t *testing.T) {
		pendingID := insertRejectTestEmployee(t, ctx, pool, "idem-"+uuid.NewString()+"@giki.edu.pk", "03005555555", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, pendingID) })
		_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, pendingID)
		require.NoError(t, err)
		first, err := svc.RejectEmployee(ctx, pendingID)
		require.NoError(t, err)
		require.True(t, first.AccountRetained)
		require.Equal(t, NotificationStatusEnqueued, first.NotificationStatus)

		var email string
		require.NoError(t, pool.QueryRow(ctx, `SELECT email FROM giki_wallet.users WHERE id = $1`, pendingID).Scan(&email))
		require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, pendingID))

		second, err := svc.RejectEmployee(ctx, pendingID)
		require.NoError(t, err)
		require.True(t, second.AlreadyRejected)
		require.Equal(t, NotificationStatusAlreadyQueued, second.NotificationStatus)

		require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, pendingID))
	})

	t.Run("approve rejected employee blocked", func(t *testing.T) {
		rejectedID := insertRejectTestEmployee(t, ctx, pool, "approve-block-"+uuid.NewString()+"@giki.edu.pk", "03006666666", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, rejectedID) })
		_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, rejectedID)
		require.NoError(t, err)
		_, err = svc.RejectEmployee(ctx, rejectedID)
		require.NoError(t, err)
		_, err = svc.ApproveEmployee(ctx, rejectedID)
		require.Error(t, err)
		require.Equal(t, ErrAlreadyRejected.Error(), err.Error())
	})

	t.Run("reject clears verification tokens", func(t *testing.T) {
		approvedPendingID := insertRejectTestEmployee(t, ctx, pool, "approved-pending-"+uuid.NewString()+"@giki.edu.pk", "03007777777", "EMPLOYEE", true, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, approvedPendingID) })
		userQ := user_db.New(pool)
		require.NoError(t, userQ.CreateAccessToken(ctx, user_db.CreateAccessTokenParams{
			TokenHash: strings.Repeat("a", 64),
			UserID:    approvedPendingID,
			Type:      "EMAIL_VERIFICATION",
			ExpiresAt: time.Now().Add(time.Hour),
		}))
		result, err := svc.RejectEmployee(ctx, approvedPendingID)
		require.NoError(t, err)
		require.False(t, result.AlreadyRejected)
		var tokenCount int
		err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.access_tokens WHERE user_id = $1`, approvedPendingID).Scan(&tokenCount)
		require.NoError(t, err)
		require.Equal(t, 0, tokenCount)
	})

	t.Run("delete blocked when wallet exists", func(t *testing.T) {
		retainedID := insertRejectTestEmployee(t, ctx, pool, "wallet-"+uuid.NewString()+"@giki.edu.pk", "03008888888", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, retainedID) })
		_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Test', 'ACTIVE')`, retainedID)
		require.NoError(t, err)
		result, err := svc.RejectEmployee(ctx, retainedID)
		require.NoError(t, err)
		require.True(t, result.AccountRetained)
		require.False(t, result.AccountDeleted)
		require.False(t, result.AccountDeletionFailed)
		require.NotNil(t, result.User)
		require.NotNil(t, result.User.RejectedAt)
	})

	t.Run("unexpected delete failure retains rejection", func(t *testing.T) {
		installUnexpectedDeleteBlocker(t, ctx, pool)
		id := insertRejectTestEmployee(t, ctx, pool, "delete-fail-"+uuid.NewString()+"@giki.edu.pk", "03009999999", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })

		result, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.True(t, result.RejectionCommitted)
		require.True(t, result.AccountDeletionFailed)
		require.True(t, result.AccountRetained)
		require.False(t, result.AccountDeleted)
		require.Equal(t, NotificationStatusEnqueued, result.NotificationStatus)

		var rejectedAt *time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT rejected_at FROM giki_wallet.employee_profiles WHERE user_id = $1`, id).Scan(&rejectedAt))
		require.NotNil(t, rejectedAt)
	})

	t.Run("retry after delete failure recovers without duplicate email", func(t *testing.T) {
		installUnexpectedDeleteBlocker(t, ctx, pool)
		id := insertRejectTestEmployee(t, ctx, pool, "retry-"+uuid.NewString()+"@giki.edu.pk", "03001010101", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })

		var email string
		require.NoError(t, pool.QueryRow(ctx, `SELECT email FROM giki_wallet.users WHERE id = $1`, id).Scan(&email))

		first, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.True(t, first.AccountDeletionFailed)
		require.Equal(t, NotificationStatusEnqueued, first.NotificationStatus)

		second, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.True(t, second.AlreadyRejected)
		require.True(t, second.AccountDeletionFailed)
		require.Equal(t, NotificationStatusAlreadyQueued, second.NotificationStatus)

		removeUnexpectedDeleteBlocker(t, ctx, pool)

		third, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.True(t, third.AlreadyRejected)
		require.True(t, third.AccountDeleted)

		require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
	})

	t.Run("email reused after delete gets its own notification", func(t *testing.T) {
		email := "reuse-mail-" + uuid.NewString() + "@giki.edu.pk"
		phone := "03008" + strings.ReplaceAll(uuid.NewString(), "-", "")[:6]
		firstID := insertRejectTestEmployee(t, ctx, pool, email, phone, "EMPLOYEE", false, false)
		first, err := svc.RejectEmployee(ctx, firstID)
		require.NoError(t, err)
		require.True(t, first.AccountDeleted)

		secondID := insertRejectTestEmployee(t, ctx, pool, email, phone, "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, secondID) })
		second, err := svc.RejectEmployee(ctx, secondID)
		require.NoError(t, err)
		require.Equal(t, NotificationStatusEnqueued, second.NotificationStatus)
		require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, secondID))
	})

	t.Run("legacy email-only job does not suppress new application", func(t *testing.T) {
		email := "legacy-" + uuid.NewString() + "@giki.edu.pk"
		phone := "03007" + strings.ReplaceAll(uuid.NewString(), "-", "")[:6]
		id := insertRejectTestEmployee(t, ctx, pool, email, phone, "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
		_, err := pool.Exec(ctx, `
			INSERT INTO giki_wallet.jobs (job_type, payload, status)
			VALUES ($1, $2::jsonb, 'PENDING')
		`, "SEND_EMPLOYEE_REJECTED_EMAIL", `{"email":"`+email+`","name":"Legacy Only"}`)
		require.NoError(t, err)

		result, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.Equal(t, NotificationStatusEnqueued, result.NotificationStatus)
		require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
	})

	t.Run("retry after missing notification enqueues once", func(t *testing.T) {
		id := insertRejectTestEmployee(t, ctx, pool, "retry-miss-"+uuid.NewString()+"@giki.edu.pk", "03001414141", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
		_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
		require.NoError(t, err)
		first, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.Equal(t, NotificationStatusEnqueued, first.NotificationStatus)
		_, err = pool.Exec(ctx, `
			DELETE FROM giki_wallet.jobs
			WHERE job_type = 'SEND_EMPLOYEE_REJECTED_EMAIL' AND payload->>'rejected_user_id' = $1
		`, id.String())
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			UPDATE giki_wallet.employee_rejection_notifications
			SET active_job_id = NULL, updated_at = NOW()
			WHERE rejected_user_id = $1
		`, id)
		require.NoError(t, err)

		second, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.True(t, second.AlreadyRejected)
		require.Equal(t, NotificationStatusEnqueued, second.NotificationStatus)
		require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
	})

	t.Run("re-register email and phone after delete", func(t *testing.T) {
		email := "reregister-" + uuid.NewString() + "@giki.edu.pk"
		phone := "03009" + strings.ReplaceAll(uuid.NewString(), "-", "")[:5]
		userID := insertRejectTestEmployee(t, ctx, pool, email, phone, "EMPLOYEE", false, false)
		result, err := svc.RejectEmployee(ctx, userID)
		require.NoError(t, err)
		require.True(t, result.AccountDeleted, "expected delete to release unique constraints")

		var emailCount, phoneCount int
		require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.users WHERE email = $1`, email).Scan(&emailCount))
		require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.users WHERE phone_number = $1`, phone).Scan(&phoneCount))
		require.Equal(t, 0, emailCount)
		require.Equal(t, 0, phoneCount)

		newID := insertRejectTestEmployee(t, ctx, pool, email, phone, "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, newID) })
		require.NotEqual(t, userID, newID)
	})
}

func TestRejectEmployeeEnqueueFailureRetainsAccount(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	installRejectionJobInsertBlocker(t, ctx, pool)
	t.Cleanup(func() { removeRejectionJobInsertBlocker(t, ctx, pool) })

	svc := NewService(pool, worker.NewWorker(pool, nil))
	id := insertRejectTestEmployee(t, ctx, pool, "enqueue-fail-"+uuid.NewString()+"@giki.edu.pk", "03002121212", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })

	result, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.True(t, result.RejectionCommitted)
	require.Equal(t, NotificationStatusEnqueueFailed, result.NotificationStatus)
	require.True(t, result.AccountRetained)
	require.False(t, result.AccountDeleted)
	require.NotNil(t, result.User)
	require.NotNil(t, result.User.RejectedAt)
	require.Equal(t, 0, countRejectionJobsForUser(t, ctx, pool, id))

	removeRejectionJobInsertBlocker(t, ctx, pool)

	retry, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.True(t, retry.AlreadyRejected)
	require.Equal(t, NotificationStatusEnqueued, retry.NotificationStatus)
	require.True(t, retry.AccountDeleted)
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestRejectEmployeeRetainedRetryNoDuplicateJobs(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "dup-queue-"+uuid.NewString()+"@giki.edu.pk", "03002222222", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
	require.NoError(t, err)

	first, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.Equal(t, NotificationStatusEnqueued, first.NotificationStatus)
	require.True(t, first.AccountRetained)
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))

	for range 3 {
		again, err := svc.RejectEmployee(ctx, id)
		require.NoError(t, err)
		require.True(t, again.AlreadyRejected)
		require.Equal(t, NotificationStatusAlreadyQueued, again.NotificationStatus)
		require.True(t, again.AccountRetained)
	}
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestRejectEmployeeFKRetainAfterSuccessfulEnqueue(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "fk-retain-"+uuid.NewString()+"@giki.edu.pk", "03002323232", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
	require.NoError(t, err)

	result, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.Equal(t, NotificationStatusEnqueued, result.NotificationStatus)
	require.True(t, result.AccountRetained)
	require.False(t, result.AccountDeleted)
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestHandlerRejectEmployeeAuditOnEnqueueFailure(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	installRejectionJobInsertBlocker(t, ctx, pool)
	t.Cleanup(func() { removeRejectionJobInsertBlocker(t, ctx, pool) })

	jobs := worker.NewWorker(pool, nil)
	svc := NewService(pool, jobs)
	auditSvc := audit.NewService(pool)
	handler := NewHandler(svc, auditSvc)

	id := insertRejectTestEmployee(t, ctx, pool, "audit-enqueue-"+uuid.NewString()+"@giki.edu.pk", "03002424242", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })

	r := chi.NewRouter()
	r.Post("/admin/users/{user_id}/reject", handler.HandlerRejectEmployee)

	req := httptest.NewRequest(http.MethodPost, "/admin/users/"+id.String()+"/reject", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var details []byte
	err := pool.QueryRow(ctx, `
		SELECT details FROM giki_wallet.system_audit_logs
		WHERE action = $1 AND target_id = $2
		ORDER BY created_at DESC LIMIT 1
	`, audit.ActionAdminRejectEmployee, id).Scan(&details)
	require.NoError(t, err)

	var auditDetails map[string]interface{}
	require.NoError(t, json.Unmarshal(details, &auditDetails))
	require.Equal(t, "enqueue_failed", auditDetails["notification_status"])
	require.Equal(t, true, auditDetails["account_retained"])
	require.Equal(t, false, auditDetails["account_deleted"])
}

func TestRejectEmployeeNotificationRecovery(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "notify-"+uuid.NewString()+"@giki.edu.pk", "03001616161", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	var email, name string
	require.NoError(t, pool.QueryRow(ctx, `SELECT email, name FROM giki_wallet.users WHERE id = $1`, id).Scan(&email, &name))

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	status := svc.enqueueRejectionNotification(canceledCtx, id, email, name)
	require.Equal(t, NotificationStatusEnqueueFailed, status)

	status = svc.enqueueRejectionNotification(ctx, id, email, name)
	require.Equal(t, NotificationStatusEnqueued, status)

	status = svc.enqueueRejectionNotification(ctx, id, email, name)
	require.Equal(t, NotificationStatusAlreadyQueued, status)
}

func TestConcurrentRejectEmployeeFirstNotificationEnqueue(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "reject-race-"+uuid.NewString()+"@giki.edu.pk", "03002020202", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
	require.NoError(t, err)

	const n = 32
	var wg sync.WaitGroup
	type outcome struct {
		notificationStatus string
		alreadyRejected    bool
	}
	errs := make(chan error, n)
	outcomes := make(chan outcome, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := svc.RejectEmployee(ctx, id)
			if err != nil {
				errs <- err
				return
			}
			outcomes <- outcome{
				notificationStatus: result.NotificationStatus,
				alreadyRejected:    result.AlreadyRejected,
			}
		}()
	}
	wg.Wait()
	close(outcomes)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent RejectEmployee failed: %v", err)
	}

	enqueued := 0
	alreadyQueued := 0
	firstReject := 0
	retryReject := 0
	for o := range outcomes {
		switch o.notificationStatus {
		case NotificationStatusEnqueued, NotificationStatusAlreadyQueued:
			if o.notificationStatus == NotificationStatusEnqueued {
				enqueued++
			} else {
				alreadyQueued++
			}
		default:
			t.Fatalf("unexpected notification status: %s", o.notificationStatus)
		}
		if o.alreadyRejected {
			retryReject++
		} else {
			firstReject++
		}
	}
	require.Equal(t, 1, enqueued, "exactly one caller should win the notification enqueue")
	require.Equal(t, n-1, alreadyQueued, "other callers should observe the linked notification")
	require.Equal(t, 1, firstReject, "exactly one caller should perform the initial rejection")
	require.Equal(t, n-1, retryReject, "other callers should observe already_rejected")
	require.Equal(t, 1, countRejectionNotifications(t, ctx, pool, id))
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))

	retry, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.Equal(t, NotificationStatusAlreadyQueued, retry.NotificationStatus)
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestApproveRejectSerializationRejectionWins(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "serial-reject-"+uuid.NewString()+"@giki.edu.pk", "03002525252", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
	require.NoError(t, err)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT user_id FROM giki_wallet.employee_profiles WHERE user_id = $1 FOR UPDATE`, id)
	require.NoError(t, err)

	rejectDone := make(chan error, 1)
	go func() {
		_, err := svc.RejectEmployee(ctx, id)
		rejectDone <- err
	}()

	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, <-rejectDone)

	_, approveErr := svc.ApproveEmployee(ctx, id)
	require.Error(t, approveErr)
	require.Equal(t, ErrAlreadyRejected.Error(), approveErr.Error())

	var tokenCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.access_tokens WHERE user_id = $1`, id).Scan(&tokenCount))
	require.Equal(t, 0, tokenCount)

	var isActive bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT is_active FROM giki_wallet.users WHERE id = $1`, id).Scan(&isActive))
	require.False(t, isActive)
}

func TestApproveRejectSerializationApprovalWins(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "serial-approve-"+uuid.NewString()+"@giki.edu.pk", "03002626262", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT user_id FROM giki_wallet.employee_profiles WHERE user_id = $1 FOR UPDATE`, id)
	require.NoError(t, err)

	approveDone := make(chan error, 1)
	go func() {
		_, err := svc.ApproveEmployee(ctx, id)
		approveDone <- err
	}()

	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, <-approveDone)

	var tokenCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.access_tokens WHERE user_id = $1`, id).Scan(&tokenCount))
	require.GreaterOrEqual(t, tokenCount, 1)

	var isActive bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT is_active FROM giki_wallet.users WHERE id = $1`, id).Scan(&isActive))
	require.True(t, isActive)

	_, err = pool.Exec(ctx, `UPDATE giki_wallet.users SET is_verified = TRUE WHERE id = $1`, id)
	require.NoError(t, err)

	_, rejectErr := svc.RejectEmployee(ctx, id)
	require.Error(t, rejectErr)
	require.Equal(t, ErrAlreadyVerified.Error(), rejectErr.Error())

	var rejectedAt *time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT rejected_at FROM giki_wallet.employee_profiles WHERE user_id = $1`, id).Scan(&rejectedAt))
	require.Nil(t, rejectedAt)

	require.NoError(t, pool.QueryRow(ctx, `SELECT is_active FROM giki_wallet.users WHERE id = $1`, id).Scan(&isActive))
	require.True(t, isActive)
}

func TestConcurrentFirstRejectionNotificationEnqueue(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	rejectedUserID := uuid.New()
	var wg sync.WaitGroup
	statuses := make(chan string, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses <- svc.enqueueRejectionNotification(ctx, rejectedUserID, "concurrent-"+uuid.NewString()+"@giki.edu.pk", "Concurrent")
		}()
	}
	wg.Wait()
	close(statuses)

	enqueued := 0
	alreadyQueued := 0
	for status := range statuses {
		switch status {
		case NotificationStatusEnqueued:
			enqueued++
		case NotificationStatusAlreadyQueued:
			alreadyQueued++
		default:
			t.Fatalf("unexpected notification status: %s", status)
		}
	}
	require.Equal(t, 1, enqueued)
	require.Equal(t, 31, alreadyQueued)
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, rejectedUserID))
	require.Equal(t, 1, countRejectionNotifications(t, ctx, pool, rejectedUserID))
}

func TestRejectEmployeeConcurrentRetryAfterDelivered(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "concurrent2-"+uuid.NewString()+"@giki.edu.pk", "03001717171", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
	require.NoError(t, err)

	first, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.Equal(t, NotificationStatusEnqueued, first.NotificationStatus)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.employee_rejection_notifications
		SET delivery_status = 'SENT', sent_at = NOW(), active_job_id = NULL
		WHERE rejected_user_id = $1
	`, id)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE payload->>'rejected_user_id' = $1`, id.String())
	require.NoError(t, err)

	var wg sync.WaitGroup
	statuses := make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := svc.RejectEmployee(ctx, id)
			require.NoError(t, err)
			statuses <- result.NotificationStatus
		}()
	}
	wg.Wait()
	close(statuses)
	for status := range statuses {
		require.Equal(t, NotificationStatusAlreadyDelivered, status)
	}
	require.Equal(t, 0, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestRejectEmployeePrunedJobDoesNotAllowDuplicateNotification(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "prune-"+uuid.NewString()+"@giki.edu.pk", "03001818181", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.employee_rejection_notifications
		SET delivery_status = 'SENT', sent_at = NOW(), active_job_id = NULL
		WHERE rejected_user_id = $1
	`, id)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE payload->>'rejected_user_id' = $1`, id.String())
	require.NoError(t, err)

	second, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.Equal(t, NotificationStatusAlreadyDelivered, second.NotificationStatus)
	require.Equal(t, 0, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestRejectEmployeeRecoversAfterTerminalDeliveryFailure(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, worker.NewWorker(pool, nil))

	id := insertRejectTestEmployee(t, ctx, pool, "terminal-fail-"+uuid.NewString()+"@giki.edu.pk", "03001919191", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })
	_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, id)
	require.NoError(t, err)

	_, err = svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.employee_rejection_notifications
		SET delivery_status = 'FAILED', active_job_id = NULL, last_error = 'smtp unavailable'
		WHERE rejected_user_id = $1
	`, id)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE payload->>'rejected_user_id' = $1`, id.String())
	require.NoError(t, err)

	retry, err := svc.RejectEmployee(ctx, id)
	require.NoError(t, err)
	require.Equal(t, NotificationStatusEnqueued, retry.NotificationStatus)
	require.Equal(t, 1, countRejectionJobsForUser(t, ctx, pool, id))
}

func TestHandlerRejectEmployeeAuditOnDeleteFailure(t *testing.T) {
	pool := openRejectTestPool(t)
	ctx := context.Background()
	installUnexpectedDeleteBlocker(t, ctx, pool)
	t.Cleanup(func() { removeUnexpectedDeleteBlocker(t, ctx, pool) })

	jobs := worker.NewWorker(pool, nil)
	svc := NewService(pool, jobs)
	auditSvc := audit.NewService(pool)
	handler := NewHandler(svc, auditSvc)

	id := insertRejectTestEmployee(t, ctx, pool, "audit-"+uuid.NewString()+"@giki.edu.pk", "03001212121", "EMPLOYEE", false, false)
	t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, id) })

	r := chi.NewRouter()
	r.Post("/admin/users/{user_id}/reject", handler.HandlerRejectEmployee)

	req := httptest.NewRequest(http.MethodPost, "/admin/users/"+id.String()+"/reject", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.system_audit_logs
		WHERE action = $1 AND target_id = $2
	`, audit.ActionAdminRejectEmployee, id).Scan(&count)
	require.NoError(t, err)
	require.GreaterOrEqual(t, count, 1)
}

func openRejectTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	assertTestDatabaseURL(t, databaseURL)
	applyTestMigrations(t, databaseURL)

	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))

	var rejectedAtColumn bool
	err = pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'giki_wallet'
			  AND table_name = 'employee_profiles'
			  AND column_name = 'rejected_at'
		)`).Scan(&rejectedAtColumn)
	require.NoError(t, err)
	require.True(t, rejectedAtColumn, "migration 026 must provide employee_profiles.rejected_at")

	return pool
}

func assertTestDatabaseURL(t *testing.T, databaseURL string) {
	t.Helper()
	lower := strings.ToLower(databaseURL)
	if !strings.Contains(lower, "localhost") &&
		!strings.Contains(lower, "127.0.0.1") &&
		!strings.Contains(lower, "test") {
		t.Fatalf("TEST_DATABASE_URL must target a local or test database")
	}
}

func applyTestMigrations(t *testing.T, databaseURL string) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	backendDir := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	schemaDir := filepath.Join(backendDir, "sql", "schema")

	cmd := exec.Command(
		"go", "run", "github.com/pressly/goose/v3/cmd/goose@v3.24.1",
		"-dir", schemaDir, "postgres", databaseURL, "up",
	)
	cmd.Dir = backendDir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "goose up failed: %s", string(out))

	db, err := sql.Open("pgx", databaseURL)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	var version int64
	err = db.QueryRow(`SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version`).Scan(&version)
	require.NoError(t, err)
	require.GreaterOrEqual(t, version, int64(28), "expected migration 028 to be applied")
}

func countRejectionNotifications(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.employee_rejection_notifications
		WHERE rejected_user_id = $1
	`, userID).Scan(&count)
	require.NoError(t, err)
	return count
}

func countRejectionJobsForUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.jobs
		WHERE job_type = 'SEND_EMPLOYEE_REJECTED_EMAIL'
		  AND payload->>'rejected_user_id' = $1
	`, userID.String()).Scan(&count)
	require.NoError(t, err)
	return count
}

func installUnexpectedDeleteBlocker(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION giki_wallet.test_block_user_delete()
		RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'simulated unexpected user delete failure';
		END;
		$$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DROP TRIGGER IF EXISTS test_block_user_delete ON giki_wallet.users`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		CREATE TRIGGER test_block_user_delete
		BEFORE DELETE ON giki_wallet.users
		FOR EACH ROW EXECUTE FUNCTION giki_wallet.test_block_user_delete()`)
	require.NoError(t, err)
	t.Cleanup(func() { removeUnexpectedDeleteBlocker(t, ctx, pool) })
}

func installRejectionJobInsertBlocker(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION giki_wallet.test_block_rejection_job_insert()
		RETURNS trigger AS $$
		BEGIN
			IF NEW.job_type = 'SEND_EMPLOYEE_REJECTED_EMAIL' THEN
				RAISE EXCEPTION 'simulated rejection job enqueue failure';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DROP TRIGGER IF EXISTS test_block_rejection_job_insert ON giki_wallet.jobs`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		CREATE TRIGGER test_block_rejection_job_insert
		BEFORE INSERT ON giki_wallet.jobs
		FOR EACH ROW EXECUTE FUNCTION giki_wallet.test_block_rejection_job_insert()`)
	require.NoError(t, err)
}

func removeRejectionJobInsertBlocker(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, _ = pool.Exec(ctx, `DROP TRIGGER IF EXISTS test_block_rejection_job_insert ON giki_wallet.jobs`)
	_, _ = pool.Exec(ctx, `DROP FUNCTION IF EXISTS giki_wallet.test_block_rejection_job_insert()`)
}

func removeUnexpectedDeleteBlocker(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, _ = pool.Exec(ctx, `DROP TRIGGER IF EXISTS test_block_user_delete ON giki_wallet.users`)
	_, _ = pool.Exec(ctx, `DROP FUNCTION IF EXISTS giki_wallet.test_block_user_delete()`)
}

func insertRejectTestEmployee(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email, phone, userType string, isActive, isVerified bool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, password_algo, user_type, is_active, is_verified)
		VALUES ($1, $2, $3, 'test-hash', 'BCRYPT', $4, $5, $6)
		RETURNING id
	`, "Reject Test", email, phone, userType, isActive, isVerified).Scan(&id)
	require.NoError(t, err)
	if strings.EqualFold(userType, "EMPLOYEE") {
		_, err = pool.Exec(ctx, `INSERT INTO giki_wallet.employee_profiles (user_id) VALUES ($1)`, id)
		require.NoError(t, err)
	}
	return id
}

func cleanupRejectUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	removeUnexpectedDeleteBlocker(t, ctx, pool)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.employee_rejection_notifications WHERE rejected_user_id = $1`, id)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE payload->>'rejected_user_id' = $1`, id.String())
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE user_id = $1`, id)
	authQ := authdb.New(pool)
	_ = authQ.RevokeAllRefreshTokensForUser(ctx, id)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id = $1`, id)
}
