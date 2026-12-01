package payment

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/stretchr/testify/require"
)

type stubGatewayAt struct {
	status gateway.Status
	code   string
	err    error
}

func (s stubGatewayAt) SubmitMWallet(context.Context, gateway.MWalletInitiateRequest) (*gateway.MWalletInitiateResponse, error) {
	return nil, errors.New("not implemented")
}
func (s stubGatewayAt) InitiateCard(context.Context, gateway.CardInitiateRequest) (*gateway.CardInitiateResponse, error) {
	return nil, errors.New("not implemented")
}
func (s stubGatewayAt) Inquiry(context.Context, gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &gateway.InquiryResponse{
		Status:              s.status,
		ResponseCode:        s.code,
		PaymentResponseCode: s.code,
		Message:             "stub",
	}, nil
}
func (s stubGatewayAt) ParseAndVerifyCardCallback(context.Context, map[string]string) (*gateway.CardCallback, error) {
	return nil, errors.New("not implemented")
}

func TestReconcile_GatewayUnreachableDoesNotFail(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-GW-DOWN-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{err: errors.New("connection refused")}

	for attempt := 1; attempt <= 3; attempt++ {
		require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, attempt))
	}
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestReconcile_PendingExhaustionDoesNotFail(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-PENDING-EXH-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusPending, code: "157"}

	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 3))
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestReconcile_DefinitiveFailureMarksFailed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-DEF-FAIL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusFailed, code: "004"}

	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 1))
	require.Equal(t, "FAILED", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestReconcile_UnknownResponseDoesNotFail(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-UNK-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusUnknown, code: "888"}

	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 3))
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestReconcile_LaterSuccessAfterUnreachable(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-LATE-OK-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 25000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{err: errors.New("timeout")}
	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 3))
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))

	svc.gatewayClient = stubGatewayAt{status: gateway.StatusSuccess, code: "000"}
	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 1))
	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))
	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, credited)
}

func TestFinalize_PendingCannotOverwriteSuccess(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-PROT-SUCC-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 15000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	_, err = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, err)

	terminal, err := svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusPending, "still pending", "157", "", nil)
	require.NoError(t, err)
	require.False(t, terminal)
	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestFinalize_UnknownCannotOverwriteFailed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-PROT-FAIL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 12000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusFailed, code: "004"}
	require.NoError(t, svc.ReconcileTransaction(ctx, txnRefNo, 1))

	terminal, err := svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusUnknown, "unknown", "888", "", nil)
	require.NoError(t, err)
	require.False(t, terminal)
	require.Equal(t, "FAILED", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestFinalize_SuccessCanRecoverFromFailed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-FAIL-TO-OK-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "FAILED", 18000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	_, err = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "paid", "000", "rrn", nil)
	require.NoError(t, err)
	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))
	row, err := q.GetTransactionByTxnRefNo(ctx, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, paymentdb.CurrentStatusSUCCESS, row.Status)
}

func TestCheckTransactionStatus_180sDoesNotFinalizeOrFail(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-180-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 9000)
	_, err = tx.Exec(ctx, `
		UPDATE giki_wallet.gateway_transactions
		SET created_at = NOW() - INTERVAL '5 minutes', updated_at = NOW()
		WHERE txn_ref_no = $1`, txnRefNo)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = stubGatewayAt{status: gateway.StatusPending, code: "157"}

	row, err := paymentdb.New(pool).GetTransactionByTxnRefNo(ctx, txnRefNo)
	require.NoError(t, err)

	result, err := svc.checkTransactionStatus(ctx, row)
	require.NoError(t, err)
	require.Equal(t, PaymentStatusPending, result.Status)
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func TestConcurrentFinalize_StalePendingDoesNotOverwriteSuccess(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-RACE-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 22000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	}()
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		_, _ = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusPending, "pending", "157", "", nil)
	}()
	wg.Wait()

	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))
	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}
