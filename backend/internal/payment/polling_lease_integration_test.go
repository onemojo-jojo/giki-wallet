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

func setGatewayPollingState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string, polling bool, startedAt *time.Time, ownerID *uuid.UUID) {
	t.Helper()
	var ts pgtype.Timestamptz
	if startedAt != nil {
		ts = pgtype.Timestamptz{Time: *startedAt, Valid: true}
	}
	var owner pgtype.UUID
	if ownerID != nil {
		owner = pgtype.UUID{Bytes: *ownerID, Valid: true}
	}
	_, err := pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET is_polling = $2, polling_started_at = $3, polling_owner_id = $4, updated_at = NOW()
		WHERE txn_ref_no = $1
	`, txnRefNo, polling, ts, owner)
	require.NoError(t, err)
}

func setGatewayPollingStateUpdatedAt(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string, polling bool, startedAt *time.Time, updatedAt time.Time, ownerID *uuid.UUID) {
	t.Helper()
	var ts pgtype.Timestamptz
	if startedAt != nil {
		ts = pgtype.Timestamptz{Time: *startedAt, Valid: true}
	}
	var owner pgtype.UUID
	if ownerID != nil {
		owner = pgtype.UUID{Bytes: *ownerID, Valid: true}
	}
	_, err := pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET is_polling = $2, polling_started_at = $3, polling_owner_id = $4, updated_at = $5
		WHERE txn_ref_no = $1
	`, txnRefNo, polling, ts, owner, updatedAt)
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
	owner := uuid.New()
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &now, &owner)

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
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &expired, nil)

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
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &expired, nil)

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

	acquired, err := q.UpdatePollingStatus(ctx, txnRefNo)
	require.NoError(t, err)
	almostExpired := time.Now().Add(-140 * time.Second)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET polling_started_at = $2, updated_at = NOW()
		WHERE txn_ref_no = $1
	`, txnRefNo, almostExpired)
	require.NoError(t, err)

	require.NoError(t, q.TouchPollingLease(ctx, paymentdb.TouchPollingLeaseParams{
		TxnRefNo:       txnRefNo,
		PollingOwnerID: acquired.PollingOwnerID,
	}))
	require.NoError(t, q.ClearExpiredPollingLocks(ctx))

	refs := stalePendingRefs(t, ctx, q)
	require.NotContains(t, refs, txnRefNo)
}

func TestClearPollingStatusForOwner_OnlyClearsMatchingOwner(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-OWNER-CLEAR-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 4000)
	require.NoError(t, tx.Commit(ctx))

	acquired, err := q.UpdatePollingStatus(ctx, txnRefNo)
	require.NoError(t, err)

	wrongOwner := uuid.New()
	require.NoError(t, q.ClearPollingStatusForOwner(ctx, paymentdb.ClearPollingStatusForOwnerParams{
		TxnRefNo:       txnRefNo,
		PollingOwnerID: pgtype.UUID{Bytes: wrongOwner, Valid: true},
	}))
	var isPolling bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT is_polling FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&isPolling))
	require.True(t, isPolling)

	require.NoError(t, q.ClearPollingStatusForOwner(ctx, paymentdb.ClearPollingStatusForOwnerParams{
		TxnRefNo:       txnRefNo,
		PollingOwnerID: acquired.PollingOwnerID,
	}))
	require.NoError(t, pool.QueryRow(ctx, `SELECT is_polling FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&isPolling))
	require.False(t, isPolling)
}

func TestPollingLease_SupersededPollerDeferPreservesSuccessor(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-SUPERSEDE-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 9000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnForStaleSweep(t, ctx, pool, txnRefNo)

	ownerA := uuid.New()
	expired := time.Now().Add(-10 * time.Minute)
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &expired, &ownerA)

	require.NoError(t, q.ClearExpiredPollingLocks(ctx))

	acquiredB, err := q.UpdatePollingStatus(ctx, txnRefNo)
	require.NoError(t, err)
	require.NotEqual(t, ownerA, uuid.UUID(acquiredB.PollingOwnerID.Bytes))

	require.NoError(t, q.ClearPollingStatusForOwner(ctx, paymentdb.ClearPollingStatusForOwnerParams{
		TxnRefNo:       txnRefNo,
		PollingOwnerID: pgtype.UUID{Bytes: ownerA, Valid: true},
	}))

	var isPolling bool
	var owner pgtype.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT is_polling, polling_owner_id FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1
	`, txnRefNo).Scan(&isPolling, &owner))
	require.True(t, isPolling, "successor lease must remain active")
	require.True(t, owner.Valid)
	require.Equal(t, acquiredB.PollingOwnerID.Bytes, owner.Bytes)

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = testStubGateway{}
	svc.rateLimiter = NewRateLimiter(100)
	done := svc.pollTransactionOnce(ctx, txnRefNo, acquiredB.PollingOwnerID)
	require.True(t, done)

	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, credited)
}

func TestPollingLease_NullStartedAtRecentNotReclaimed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-NULL-RECENT-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 7000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnForStaleSweep(t, ctx, pool, txnRefNo)

	owner := uuid.New()
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, nil, &owner)

	require.NoError(t, q.ClearExpiredPollingLocks(ctx))

	var isPolling bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT is_polling FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&isPolling))
	require.True(t, isPolling)

	refs := stalePendingRefs(t, ctx, q)
	require.NotContains(t, refs, txnRefNo)
}

func TestPollingLease_NullStartedAtOldRecoverableNoDuplicateDeposit(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-NULL-OLD-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 11000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnForStaleSweep(t, ctx, pool, txnRefNo)

	owner := uuid.New()
	oldUpdated := time.Now().Add(-10 * time.Minute)
	setGatewayPollingStateUpdatedAt(t, ctx, pool, txnRefNo, true, nil, oldUpdated, &owner)

	svc := newPaymentTestService(t, pool)
	require.Contains(t, svc.StalePendingRefNos(ctx), txnRefNo)

	_, finalizeErr := svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, finalizeErr)

	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	require.NoError(t, svc.recoverMissingWalletCredit(ctx, txnRefNo, 1))
	count, err = countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}
