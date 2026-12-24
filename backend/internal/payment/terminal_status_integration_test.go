package payment

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const testPaymentPaisa = 50000

// scriptedGateway answers every inquiry with a fixed result.
type scriptedGateway struct {
	testStubGateway
	status gateway.Status
	code   string
	err    error
}

func (g scriptedGateway) Inquiry(context.Context, gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	if g.err != nil {
		return nil, g.err
	}
	return &gateway.InquiryResponse{Status: g.status, ResponseCode: g.code, PaymentResponseCode: g.code}, nil
}

func seedPayment(t *testing.T, pool *pgxpool.Pool, status string, age time.Duration) (uuid.UUID, string) {
	t.Helper()
	ctx := context.Background()
	token := uuid.NewString()
	ref := "TXN-" + token
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, ref, status, testPaymentPaisa)
	_, err = tx.Exec(ctx, `UPDATE giki_wallet.gateway_transactions
		SET created_at = NOW() - $2::interval WHERE txn_ref_no = $1`, ref, age.String())
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	return userID, ref
}

// requireCreditedOnce checks that the stored status, balance and ledger agree on one deposit.
func requireCreditedOnce(t *testing.T, pool *pgxpool.Pool, svc *Service, userID uuid.UUID, ref string) {
	t.Helper()
	ctx := context.Background()
	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, ref))
	deposits, err := countJazzCashDepositHeaders(ctx, pool, ref)
	require.NoError(t, err)
	require.Equal(t, 1, deposits)

	var entries, sum int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*)::int, COALESCE(SUM(l.amount), 0)::int
		FROM giki_wallet.ledger l JOIN giki_wallet.transactions t ON t.id = l.transaction_id
		WHERE t.type = 'JAZZCASH_DEPOSIT' AND t.reference_id = $1`, ref).Scan(&entries, &sum))
	require.Equal(t, 2, entries)
	require.Zero(t, sum)

	balance, err := svc.walletS.GetUserBalance(ctx, userID)
	require.NoError(t, err)
	require.InDelta(t, testPaymentPaisa/100.0, balance.Balance, 0.001)
}

func TestCreditFailureStaysRecoverableAfter24Hours(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "PENDING", 30*time.Hour)

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}
	svc.creditWalletHook = func(context.Context, pgx.Tx, uuid.UUID, int64, string) error {
		return errors.New("simulated credit failure")
	}
	_, err := svc.finalizeGatewayStatus(ctx, ref, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.Error(t, err)

	require.Contains(t, svc.StalePendingRefNos(ctx), ref)
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, ref))

	svc.creditWalletHook = nil
	require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
	requireCreditedOnce(t, pool, svc, userID, ref)
}

func TestLateResponseNeverOverwritesSuccess(t *testing.T) {
	for _, late := range []scriptedGateway{
		{status: gateway.StatusFailed, code: "999"},
		{status: gateway.StatusPending, code: "157"},
		{status: gateway.StatusUnknown, code: "888"},
	} {
		t.Run(string(late.status), func(t *testing.T) {
			pool := openPaymentTestPool(t)
			ctx := context.Background()
			// Older than 180s, so the status check also takes its timeout branch.
			userID, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
			svc := newPaymentTestService(t, pool)
			svc.rateLimiter = NewRateLimiter(1)
			svc.gatewayClient = late

			beforeSuccess, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
			require.NoError(t, err)
			_, err = svc.finalizeGatewayStatus(ctx, ref, gateway.StatusSuccess, "ok", "000", "rrn", nil)
			require.NoError(t, err)

			// A status check that read PENDING before the commit must not tell the user to pay again.
			result, err := svc.checkTransactionStatus(ctx, beforeSuccess)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusSuccess, result.Status)

			_, err = pool.Exec(ctx, `UPDATE giki_wallet.gateway_transactions SET is_polling = TRUE WHERE txn_ref_no = $1`, ref)
			require.NoError(t, err)
			require.True(t, svc.pollTransactionOnce(ctx, ref), "a resolved payment stops the poller")
			row, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
			require.NoError(t, err)
			require.False(t, row.IsPolling.Bool)

			// The SQL guard protects writers that skip the finalizer.
			updated, err := svc.q.UpdateGatewayTransactionStatus(ctx, paymentdb.UpdateGatewayTransactionStatusParams{
				Status: paymentdb.CurrentStatus(GatewayStatusToPaymentStatus(late.status)), TxnRefNo: ref,
			})
			require.NoError(t, err)
			require.Zero(t, updated)

			requireCreditedOnce(t, pool, svc, userID, ref)
		})
	}
}

func TestRepeatedSuccessIsIdempotent(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "PENDING", 0)
	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}

	for range 2 {
		result, err := svc.GetTransactionStatus(ctx, ref)
		require.NoError(t, err)
		require.Equal(t, PaymentStatusSuccess, result.Status)
	}
	requireCreditedOnce(t, pool, svc, userID, ref)

	// A deposit committed earlier under a wrong status must not block the correction.
	_, err := pool.Exec(ctx, `UPDATE giki_wallet.gateway_transactions SET status = 'FAILED' WHERE txn_ref_no = $1`, ref)
	require.NoError(t, err)
	_, err = svc.GetTransactionStatus(ctx, ref)
	require.NoError(t, err)
	requireCreditedOnce(t, pool, svc, userID, ref)
}

func TestConcurrentSuccessAndFailureCreditOnce(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "PENDING", 0)
	svc := newPaymentTestService(t, pool)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		status, code := gateway.StatusSuccess, "000"
		if i%2 == 1 {
			status, code = gateway.StatusFailed, "999"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.finalizeGatewayStatus(ctx, ref, status, "", code, "", nil)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	requireCreditedOnce(t, pool, svc, userID, ref)
}

func TestReconcileExhaustionLeavesPaymentRecoverable(t *testing.T) {
	for name, gw := range map[string]scriptedGateway{
		"gateway unreachable": {err: errors.New("timeout")},
		"still pending":       {status: gateway.StatusPending, code: "157"},
	} {
		t.Run(name, func(t *testing.T) {
			pool := openPaymentTestPool(t)
			ctx := context.Background()
			userID, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
			svc := newPaymentTestService(t, pool)
			svc.gatewayClient = gw

			require.NoError(t, svc.ReconcileTransaction(ctx, ref, 3))
			require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, ref))
			require.Contains(t, svc.StalePendingRefNos(ctx), ref)

			svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}
			require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
			requireCreditedOnce(t, pool, svc, userID, ref)
		})
	}
}

func TestStaleSweepBacksOffAfter24Hours(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	svc := newPaymentTestService(t, pool)

	for _, tc := range []struct {
		name        string
		paymentAge  time.Duration
		jobAge      time.Duration
		jobStatus   string
		wantInSweep bool
	}{
		{"recent payment, finished job", time.Hour, 10 * time.Minute, "COMPLETED", true},
		{"old payment, job in the last 6 hours", 30 * time.Hour, time.Hour, "COMPLETED", false},
		{"old payment, older job", 30 * time.Hour, 7 * time.Hour, "COMPLETED", true},
		{"old payment, job still queued", 30 * time.Hour, 7 * time.Hour, "PENDING", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, ref := seedPayment(t, pool, "PENDING", tc.paymentAge)
			_, err := pool.Exec(ctx, `INSERT INTO giki_wallet.jobs (job_type, payload, status, created_at, run_at)
				VALUES ('RECONCILE_PAYMENT', jsonb_build_object('txn_ref_no', $1::text), $2, NOW() - $3::interval, NOW() + INTERVAL '1 day')`,
				ref, tc.jobStatus, tc.jobAge.String())
			require.NoError(t, err)
			if tc.wantInSweep {
				require.Contains(t, svc.StalePendingRefNos(ctx), ref)
			} else {
				require.NotContains(t, svc.StalePendingRefNos(ctx), ref)
			}
		})
	}
}

// With one pooled connection, any second checkout inside the transaction blocks until the deadline.
func TestFinalizeUsesOnePoolConnection(t *testing.T) {
	setup := openPaymentTestPool(t)
	userID, ref := seedPayment(t, setup, "PENDING", 0)

	config := setup.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(context.Background(), config)
	require.NoError(t, err)
	t.Cleanup(single.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc := newPaymentTestService(t, single)
	_, err = svc.finalizeGatewayStatus(ctx, ref, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, err)
	requireCreditedOnce(t, setup, svc, userID, ref)
}
