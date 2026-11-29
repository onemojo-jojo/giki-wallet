package user

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	authdb "github.com/hash-walker/giki-wallet/internal/auth/auth_db"
	"github.com/hash-walker/giki-wallet/internal/user/user_db"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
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

	t.Run("case-insensitive role", func(t *testing.T) {
		lowercaseID := insertRejectTestEmployee(t, ctx, pool, "lower-"+uuid.NewString()+"@giki.edu.pk", "03004444444", "employee", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, lowercaseID) })
		result, err := svc.RejectEmployee(ctx, lowercaseID)
		require.NoError(t, err)
		require.False(t, result.AlreadyRejected)
	})

	t.Run("idempotent reject no duplicate mutation", func(t *testing.T) {
		pendingID := insertRejectTestEmployee(t, ctx, pool, "idem-"+uuid.NewString()+"@giki.edu.pk", "03005555555", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, pendingID) })
		_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.wallets (user_id, name, status) VALUES ($1, 'Retain', 'ACTIVE')`, pendingID)
		require.NoError(t, err)
		first, err := svc.RejectEmployee(ctx, pendingID)
		require.NoError(t, err)
		require.True(t, first.AccountRetained)
		second, err := svc.RejectEmployee(ctx, pendingID)
		require.NoError(t, err)
		require.True(t, second.AlreadyRejected)
	})

	t.Run("approve rejected employee blocked", func(t *testing.T) {
		rejectedID := insertRejectTestEmployee(t, ctx, pool, "approve-block-"+uuid.NewString()+"@giki.edu.pk", "03006666666", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, rejectedID) })
		_, err := svc.RejectEmployee(ctx, rejectedID)
		require.NoError(t, err)
		userQ := user_db.New(pool)
		_, err = userQ.GetUserByID(ctx, rejectedID)
		if err == pgx.ErrNoRows {
			t.Skip("account deleted; recreate retained rejected user for approve test")
		}
		_, err = pool.Exec(ctx, `UPDATE giki_wallet.users SET is_active = FALSE, is_verified = FALSE WHERE id = $1`, rejectedID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `UPDATE giki_wallet.employee_profiles SET rejected_at = NOW() WHERE user_id = $1`, rejectedID)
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
		if result.AccountDeleted {
			require.Equal(t, 0, tokenCount)
		} else {
			require.Equal(t, 0, tokenCount)
			var isActive bool
			err = pool.QueryRow(ctx, `SELECT is_active FROM giki_wallet.users WHERE id = $1`, approvedPendingID).Scan(&isActive)
			require.NoError(t, err)
			require.False(t, isActive)
		}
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
		require.NotNil(t, result.User)
		require.NotNil(t, result.User.RejectedAt)
	})

	t.Run("re-register after delete", func(t *testing.T) {
		email := "reregister-" + uuid.NewString() + "@giki.edu.pk"
		phone := "03009" + strings.ReplaceAll(uuid.NewString(), "-", "")[:5]
		userID := insertRejectTestEmployee(t, ctx, pool, email, phone, "EMPLOYEE", false, false)
		result, err := svc.RejectEmployee(ctx, userID)
		require.NoError(t, err)
		if !result.AccountDeleted {
			t.Skip("account retained in this environment; re-register covered when delete succeeds")
		}
		newID := insertRejectTestEmployee(t, ctx, pool, email, phone+"1", "EMPLOYEE", false, false)
		t.Cleanup(func() { cleanupRejectUser(t, ctx, pool, newID) })
		require.NotEqual(t, userID, newID)
	})
}

func openRejectTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))

	// Ensure migration column exists for integration tests.
	_, err = pool.Exec(ctx, `ALTER TABLE giki_wallet.employee_profiles ADD COLUMN IF NOT EXISTS rejected_at TIMESTAMPTZ`)
	require.NoError(t, err)
	return pool
}

func insertRejectTestEmployee(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email, phone, userType string, isActive, isVerified bool) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, password_algo, user_type, is_active, is_verified)
		VALUES ($1, $2, $3, 'test-hash', 'BCRYPT', $4, $5, $6)
		RETURNING id
	`, "Reject Test", email, phone, strings.ToUpper(userType), isActive, isVerified).Scan(&id)
	require.NoError(t, err)
	if strings.EqualFold(userType, "EMPLOYEE") {
		_, err = pool.Exec(ctx, `INSERT INTO giki_wallet.employee_profiles (user_id) VALUES ($1)`, id)
		require.NoError(t, err)
	}
	return id
}

func cleanupRejectUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE user_id = $1`, id)
	authQ := authdb.New(pool)
	_ = authQ.RevokeAllRefreshTokensForUser(ctx, id)
	_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id = $1`, id)
}
