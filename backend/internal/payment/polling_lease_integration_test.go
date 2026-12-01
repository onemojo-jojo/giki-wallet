package payment

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func backdateGatewayTxnForStaleSweep(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET created_at = NOW() - INTERVAL '5 minutes', updated_at = NOW()
		WHERE txn_ref_no = $1
	`, txnRefNo)
	require.NoError(t, err)
}

func setGatewayPollingState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string, polling bool, startedAt *time.Time) {
	t.Helper()
	var ts pgtype.Timestamptz
	if startedAt != nil {
		ts = pgtype.Timestamptz{Time: *startedAt, Valid: true}
	}
	_, err := pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET is_polling = $2, polling_started_at = $3, updated_at = NOW()
		WHERE txn_ref_no = $1
	`, txnRefNo, polling, ts)
	require.NoError(t, err)
}

func stalePendingRefs(t *testing.T, ctx context.Context, q *paymentdb.Queries) []string {
	t.Helper()
	rows, err := q.GetStalePendingTransactions(ctx)
	require.NoError(t, err)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.TxnRefNo)
	}
	return out
}

func TestPollingLease_ActiveLockNotReclaimed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-ACTIVE-POLL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnForStaleSweep(t, ctx, pool, txnRefNo)

	now := time.Now()
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &now)

	require.NoError(t, q.ClearExpiredPollingLocks(ctx))

	refs := stalePendingRefs(t, ctx, q)
	require.NotContains(t, refs, txnRefNo)
}

func TestPollingLease_ExpiredLockClearedAndRecoverable(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-EXPIRED-POLL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 8000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnForStaleSweep(t, ctx, pool, txnRefNo)

	expired := time.Now().Add(-10 * time.Minute)
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &expired)

	svc := newPaymentTestService(t, pool)
	refs := svc.StalePendingRefNos(ctx)
	require.Contains(t, refs, txnRefNo)

	var isPolling bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT is_polling FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&isPolling))
	require.False(t, isPolling)
}

func TestPollingLease_ExpiredLockWithFailedCreditStillRecoverable(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-POLL-FAIL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 60000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnForStaleSweep(t, ctx, pool, txnRefNo)

	expired := time.Now().Add(-10 * time.Minute)
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &expired)

	svc := newPaymentTestService(t, pool)
	require.Contains(t, svc.StalePendingRefNos(ctx), txnRefNo)

	terminal, finalizeErr := svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, finalizeErr)
	require.True(t, terminal)

	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, credited)

	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestTouchPollingLease_ExtendsActiveLease(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-TOUCH-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 3000)
	require.NoError(t, tx.Commit(ctx))

	almostExpired := time.Now().Add(-140 * time.Second)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET is_polling = TRUE, polling_started_at = $2, updated_at = NOW()
		WHERE txn_ref_no = $1
	`, txnRefNo, almostExpired)
	require.NoError(t, err)

	require.NoError(t, q.TouchPollingLease(ctx, txnRefNo))
	require.NoError(t, q.ClearExpiredPollingLocks(ctx))

	refs := stalePendingRefs(t, ctx, q)
	require.NotContains(t, refs, txnRefNo)
}
