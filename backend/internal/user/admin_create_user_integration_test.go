package user

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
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
