package user

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// The pool has one connection, so queueing the email outside the transaction
// would wait for a second one until the context expires.
func TestAdminCreateUserQueuesEmailInItsTransaction(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	run := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	email := "admin-create-" + run + "@example.test"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	user, err := NewService(pool, worker.NewWorker(pool, nil)).AdminCreateUser(ctx, RegisterRequest{
		Name: "Admin Created", Email: email, PhoneNumber: run, UserType: "EMPLOYEE",
	})
	require.NoError(t, err)

	// xmin is the transaction that wrote the row.
	var sameTransaction bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT u.xmin = j.xmin
		FROM giki_wallet.users u
		JOIN giki_wallet.jobs j ON j.payload->>'email' = u.email
		WHERE u.id = $1 AND j.job_type = 'SEND_ACCOUNT_CREATED_EMAIL'`, user.ID).Scan(&sameTransaction))
	require.True(t, sameTransaction, "the user and the email job must commit together")
}

func TestAdminCreatedUserSetsPasswordWithEmailedLink(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	jobs := worker.NewWorker(pool, nil)
	users, signIn := NewService(pool, jobs), auth.NewService(pool, "test-secret", jobs)
	create := func(t *testing.T) (*User, string) {
		run := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
		user, err := users.AdminCreateUser(ctx, RegisterRequest{
			Name: "Admin Created", Email: "admin-link-" + run + "@example.test", PhoneNumber: run, UserType: "EMPLOYEE",
			Password: "sent-by-the-client",
		})
		require.NoError(t, err)

		var fields []string
		var link string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT ARRAY(SELECT jsonb_object_keys(payload) ORDER BY 1), payload->>'link'
			FROM giki_wallet.jobs
			WHERE job_type = 'SEND_ACCOUNT_CREATED_EMAIL' AND payload->>'email' = $1`, user.Email).Scan(&fields, &link))
		require.Equal(t, []string{"email", "link", "name"}, fields, "the job must hold no password")

		parsed, err := url.Parse(link)
		require.NoError(t, err)
		require.Equal(t, "/reset-password", parsed.Path)
		return user, parsed.Query().Get("token")
	}

	t.Run("works once", func(t *testing.T) {
		user, token := create(t)
		_, err := signIn.Login(ctx, auth.LoginParams{Email: user.Email, Password: "sent-by-the-client"})
		require.ErrorIs(t, err, auth.ErrInvalidPassword)

		require.NoError(t, signIn.ResetPassword(ctx, token, "chosen-by-the-user"))
		_, err = signIn.Login(ctx, auth.LoginParams{Email: user.Email, Password: "chosen-by-the-user"})
		require.NoError(t, err)

		require.ErrorIs(t, signIn.ResetPassword(ctx, token, "second-use"), auth.ErrInvalidVerificationToken)
	})

	t.Run("expires after three days", func(t *testing.T) {
		user, token := create(t)
		var expiresAt time.Time
		require.NoError(t, pool.QueryRow(ctx, `SELECT expires_at FROM giki_wallet.access_tokens WHERE user_id = $1`, user.ID).Scan(&expiresAt))
		require.WithinDuration(t, time.Now().Add(72*time.Hour), expiresAt, time.Minute)

		_, err := pool.Exec(ctx, `UPDATE giki_wallet.access_tokens SET expires_at = NOW() - INTERVAL '1 minute' WHERE user_id = $1`, user.ID)
		require.NoError(t, err)
		require.ErrorIs(t, signIn.ResetPassword(ctx, token, "too-late"), auth.ErrVerificationTokenExpired)
	})
}
