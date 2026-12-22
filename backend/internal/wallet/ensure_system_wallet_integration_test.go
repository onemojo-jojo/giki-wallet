// System-wallet provisioning integration tests. Requires TEST_DATABASE_URL.
// These tests delete shared rows (Transport Revenue / GIKI Wallet) by name; run packages serially:
// go test -p 1 ./... (see README.md — Shared-database integration tests).
package wallet

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func removeSystemWalletForProvisioningTest(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name SystemWalletName, walletType SystemWalletType) {
	t.Helper()
	svc := NewService(pool, "test-ledger-secret")
	_, err := pool.Exec(ctx, `
		DELETE FROM giki_wallet.ledger WHERE wallet_id IN (
			SELECT id FROM giki_wallet.wallets WHERE name = $1 AND type = $2
		)
	`, string(name), string(walletType))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(name), string(walletType))
	require.NoError(t, err)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = svc.EnsureSystemWallet(cctx, name, walletType)
	})
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(name), string(walletType)).Scan(&count))
	require.Equal(t, 0, count)
}

func TestEnsureSystemWalletCreatesAndReusesRevenue(t *testing.T) {
	pool := openWalletTestPool(t)
	ctx := context.Background()
	removeSystemWalletForProvisioningTest(t, ctx, pool, TransportSystemWallet, SystemWalletRevenue)

	svc := NewService(pool, "test-ledger-secret")
	id1, err := svc.EnsureSystemWallet(ctx, TransportSystemWallet, SystemWalletRevenue)
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, id1)

	id2, err := svc.EnsureSystemWallet(ctx, TransportSystemWallet, SystemWalletRevenue)
	require.NoError(t, err)
	require.Equal(t, id1, id2)

	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(TransportSystemWallet), string(SystemWalletRevenue)).Scan(&count))
	require.Equal(t, 1, count)
}

func TestEnsureSystemWalletConcurrentCreatesSingleRow(t *testing.T) {
	pool := openWalletTestPool(t)
	ctx := context.Background()
	removeSystemWalletForProvisioningTest(t, ctx, pool, GikiWallet, SystemWalletLiability)

	svc := NewService(pool, "test-ledger-secret")
	const workers = 8
	var wg sync.WaitGroup
	ids := make([]uuid.UUID, workers)
	wg.Add(workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			<-start
			id, err := svc.EnsureSystemWallet(ctx, GikiWallet, SystemWalletLiability)
			require.NoError(t, err)
			ids[idx] = id
		}(i)
	}
	close(start)
	wg.Wait()

	base := ids[0]
	for _, id := range ids[1:] {
		require.Equal(t, base, id)
	}
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(GikiWallet), string(SystemWalletLiability)).Scan(&count))
	require.Equal(t, 1, count)
}