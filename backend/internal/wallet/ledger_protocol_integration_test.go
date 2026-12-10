package wallet

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openWalletTestPool(t *testing.T) *pgxpool.Pool {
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
	return pool
}

func TestConcurrentEnsurePersonalWalletDifferentUsers(t *testing.T) {
	pool := openWalletTestPool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	svc := NewService(pool, "test-ledger-secret")

	const users = 6
	ids := make([]uuid.UUID, users)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	for i := 0; i < users; i++ {
		err = tx.QueryRow(ctx, `
			INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
			VALUES ($1, $2, $3, 'hash', 'STUDENT') RETURNING id
		`, "u"+runID, "u-"+runID+"-"+string(rune('a'+i))+"@test.local", runID[:14]+string(rune('0'+i))).Scan(&ids[i])
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit(ctx))
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, id := range ids {
			_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.wallets WHERE user_id = $1`, id)
			_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.users WHERE id = $1`, id)
		}
	})

	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, userID := range ids {
		wg.Add(1)
		go func(userID uuid.UUID) {
			defer wg.Done()
			<-start
			require.NoError(t, svc.EnsurePersonalWallet(ctx, userID))
		}(userID)
	}
	close(start)
	wg.Wait()

	for _, userID := range ids {
		var count int
		require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE user_id = $1 AND type = 'PERSONAL'`, userID).Scan(&count))
		require.Equal(t, 1, count)
	}
}

func TestRequireSystemWalletMissingFails(t *testing.T) {
	pool := openWalletTestPool(t)
	ctx := context.Background()
	svc := NewService(pool, "test-ledger-secret")

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		DELETE FROM giki_wallet.ledger WHERE wallet_id IN (
			SELECT id FROM giki_wallet.wallets WHERE name = 'Transport Revenue' AND type = 'SYS_REVENUE'
		)
	`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE name = 'Transport Revenue' AND type = 'SYS_REVENUE'`)
	require.NoError(t, err)

	_, err = svc.RequireSystemWalletInTx(ctx, tx, TransportSystemWallet, SystemWalletRevenue)
	require.ErrorIs(t, err, ErrSystemWalletNotFound)
}