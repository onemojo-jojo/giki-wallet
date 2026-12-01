package payment

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func backdateGatewayTxnCreatedAt(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string, age time.Duration) {
	t.Helper()
	stamp := time.Now().Add(-age)
	_, err := pool.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET created_at = $2, updated_at = $2
		WHERE txn_ref_no = $1
	`, txnRefNo, stamp)
	require.NoError(t, err)
}

func insertPendingReconcileJob(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"txn_ref_no": txnRefNo})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO giki_wallet.jobs (job_type, payload, status)
		VALUES ('RECONCILE_PAYMENT', $1::jsonb, 'PENDING')
	`, payload)
	require.NoError(t, err)
}

func staleTxnRefSet(t *testing.T, ctx context.Context, q *paymentdb.Queries) map[string]struct{} {
	t.Helper()
	rows, err := q.GetStalePendingTransactions(ctx)
	require.NoError(t, err)
	out := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		out[r.TxnRefNo] = struct{}{}
	}
	return out
}

func TestStaleSweep_PendingOlderThan24HoursEligible(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-OLD-P-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 30*time.Hour)

	refs := staleTxnRefSet(t, ctx, q)
	require.Contains(t, refs, txnRefNo)
}

func TestStaleSweep_UnknownOlderThan24HoursEligible(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-OLD-U-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "UNKNOWN", 6000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 28*time.Hour)

	refs := staleTxnRefSet(t, ctx, q)
	require.Contains(t, refs, txnRefNo)
}

func TestStaleSweep_StaleReviewStillEligibleAfterMark(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-REVIEW-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 7000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 36*time.Hour)

	require.NoError(t, q.MarkStalePendingGatewayReview(ctx))

	var code string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COALESCE(gateway_status_code, '') FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1
	`, txnRefNo).Scan(&code))
	require.Equal(t, "STALE_REVIEW", code)

	refs := staleTxnRefSet(t, ctx, q)
	require.Contains(t, refs, txnRefNo)
}

func TestStaleSweep_ServiceStalePendingRefNosIncludesStaleReview(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-FETCH-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 8000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 40*time.Hour)

	svc := newPaymentTestService(t, pool)
	refs := svc.StalePendingRefNos(ctx)
	require.Contains(t, refs, txnRefNo)
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestStaleSweep_PendingReconcileJobExcludesTxn(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-JOB-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 9000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 26*time.Hour)
	insertPendingReconcileJob(t, ctx, pool, txnRefNo)

	refs := staleTxnRefSet(t, ctx, q)
	require.NotContains(t, refs, txnRefNo)
}

func TestStaleSweep_ActivePollingLeaseExcludesTxn(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-ACTIVE-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 10000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 27*time.Hour)

	now := time.Now()
	owner := uuid.New()
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &now, &owner)

	refs := staleTxnRefSet(t, ctx, q)
	require.NotContains(t, refs, txnRefNo)
}

func TestStaleSweep_ExpiredPollingLeaseIncludesTxn(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-EXPIRED-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 11000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 32*time.Hour)

	expired := time.Now().Add(-10 * time.Minute)
	setGatewayPollingState(t, ctx, pool, txnRefNo, true, &expired, nil)

	svc := newPaymentTestService(t, pool)
	require.Contains(t, svc.StalePendingRefNos(ctx), txnRefNo)
}

func TestStaleSweep_OldPendingNeverAutoFailed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-NO-AUTOFAIL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 12000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 50*time.Hour)

	svc := newPaymentTestService(t, pool)
	_ = svc.StalePendingRefNos(ctx)
	require.NoError(t, q.MarkStalePendingGatewayReview(ctx))
	_ = svc.StalePendingRefNos(ctx)

	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestStaleReview_PreservedOnPendingGatewayResponse(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-KEEP-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 14000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 38*time.Hour)
	require.NoError(t, q.MarkStalePendingGatewayReview(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusPending, code: "157"}
	_, err = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusPending, "still pending", "157", "", nil)
	require.NoError(t, err)

	var status, code, msg string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status::text, COALESCE(gateway_status_code, ''), COALESCE(gateway_message, '')
		FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1
	`, txnRefNo).Scan(&status, &code, &msg))
	require.Equal(t, "PENDING", status)
	require.Equal(t, "STALE_REVIEW", code)
	require.Contains(t, msg, "needs JazzCash verification")
}

func TestStaleReview_ReplacedOnAuthoritativeFailure(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-FAIL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 17000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 44*time.Hour)
	require.NoError(t, q.MarkStalePendingGatewayReview(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusFailed, code: "004"}
	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 1))

	var status, code, msg string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status::text, COALESCE(gateway_status_code, ''), COALESCE(gateway_message, '')
		FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1
	`, txnRefNo).Scan(&status, &code, &msg))
	require.Equal(t, "FAILED", status)
	require.Equal(t, "004", code)
	require.NotContains(t, msg, "needs JazzCash verification")
}

func TestStaleReview_ReplacedOnTerminalSuccess(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-STALE-TERM-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 16000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 42*time.Hour)
	require.NoError(t, q.MarkStalePendingGatewayReview(ctx))

	svc := newPaymentTestService(t, pool)
	_, err = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "paid", "000", "rrn", nil)
	require.NoError(t, err)

	var status, code, msg string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT status::text, COALESCE(gateway_status_code, ''), COALESCE(gateway_message, '')
		FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1
	`, txnRefNo).Scan(&status, &code, &msg))
	require.Equal(t, "SUCCESS", status)
	require.Equal(t, "000", code)
	require.Equal(t, "paid", msg)

	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, credited)
}

func TestStaleSweep_OldPendingCanFinalizeSuccessOnce(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-OLD-SUCCESS-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 30000)
	require.NoError(t, tx.Commit(ctx))
	backdateGatewayTxnCreatedAt(t, ctx, pool, txnRefNo, 29*time.Hour)

	svc := newPaymentTestService(t, pool)
	require.Contains(t, svc.StalePendingRefNos(ctx), txnRefNo)

	svc.gatewayClient = stubGatewayAt{status: gateway.StatusSuccess, code: "000"}
	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 1))
	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))

	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	require.NoError(t, svc.recoverMissingWalletCredit(ctx, txnRefNo, 1))
	count, err = countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}