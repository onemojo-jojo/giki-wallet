// Payment credit provisioning integration test. Requires TEST_DATABASE_URL.
// Temporarily removes the shared GIKI Wallet liability row; run go test -p 1 when sharing one DB
// with wallet/transport integration packages (see README.md).
package payment

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openPaymentTestPool(t *testing.T) *pgxpool.Pool {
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

func TestCreditWalletFromPaymentProvisionsWallet(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")

	_, err := pool.Exec(ctx, `
		DELETE FROM giki_wallet.ledger WHERE wallet_id IN (
			SELECT id FROM giki_wallet.wallets WHERE name = $1 AND type = $2
		)
	`, string(wallet.GikiWallet), string(wallet.SystemWalletLiability))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(wallet.GikiWallet), string(wallet.SystemWalletLiability))
	require.NoError(t, err)
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = walletSvc.EnsureSystemWallet(cctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	})

	var userID uuid.UUID
	err = pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
		VALUES ($1, $2, $3, 'hash', 'STUDENT') RETURNING id
	`, "pay-user", "pay-"+runID+"@test.local", runID[:18]).Scan(&userID)
	require.NoError(t, err)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.ledger WHERE transaction_id IN (SELECT id FROM giki_wallet.transactions WHERE reference_id LIKE $1)`, "pay-"+runID+"%")
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.transactions WHERE reference_id LIKE $1`, "pay-"+runID+"%")
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.wallets WHERE user_id = $1`, userID)
		_, _ = pool.Exec(cctx, `DELETE FROM giki_wallet.users WHERE id = $1`, userID)
	})

	svc := NewService(pool, nil, walletSvc, nil, nil, "", nil)

	txnRef := "pay-" + runID
	require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return svc.creditWalletFromPayment(ctx, tx, userID, 50000, txnRef)
	}))

	var liabilityCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(wallet.GikiWallet), string(wallet.SystemWalletLiability)).Scan(&liabilityCount))
	require.Equal(t, 1, liabilityCount)

	var walletCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE user_id = $1 AND type = 'PERSONAL'`, userID).Scan(&walletCount))
	require.Equal(t, 1, walletCount)

	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return svc.creditWalletFromPayment(ctx, tx, userID, 50000, txnRef)
	})
	require.True(t, err == nil || errors.Is(err, ErrIdempotentSuccess), "second credit should be idempotent: %v", err)

	var ledgerCount int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.ledger l
		JOIN giki_wallet.transactions t ON t.id = l.transaction_id
		WHERE t.reference_id = $1 AND l.amount > 0
	`, txnRef).Scan(&ledgerCount))
	require.Equal(t, 1, ledgerCount)
}