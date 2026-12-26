package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/config_management"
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

// recordingWorker accepts every retry without running it.
type recordingWorker struct {
	jobs []ReconcilePaymentRef
}

func (w *recordingWorker) EnqueueIn(_ context.Context, _ string, payload interface{}, _ time.Duration) error {
	w.jobs = append(w.jobs, payload.(ReconcilePaymentRef))
	return nil
}

func TestQueuedCreditRetryIsNotReportedAsSuccess(t *testing.T) {
	pool := openPaymentTestPool(t)
	userID, ref := seedPayment(t, pool, "SUCCESS", 0)
	ctx := auth.WithUser(context.Background(), userID, "STUDENT")
	worker := &recordingWorker{}
	svc := newPaymentTestService(t, pool)
	svc.workerS = worker
	svc.creditWalletHook = func(context.Context, pgx.Tx, uuid.UUID, int64, string) error {
		return errors.New("simulated credit failure")
	}
	row, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
	require.NoError(t, err)
	req := TopUpRequest{IdempotencyKey: row.IdempotencyKey, Amount: testPaymentPaisa / 100, Method: PaymentMethodMWallet}

	// The credit fails and the retry is queued: paid, but with no spendable funds yet.
	body, err := json.Marshal(req)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	NewHandler(svc, nil).TopUp(rec, httptest.NewRequest(http.MethodPost, "/payment/topup", bytes.NewReader(body)).WithContext(ctx))
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Contains(t, rec.Body.String(), `"status":"PENDING"`)
	require.Contains(t, rec.Body.String(), `"credit_pending":true`)
	require.Equal(t, []ReconcilePaymentRef{{TxnRefNo: ref, Attempt: 2}}, worker.jobs)
	credited, err := svc.walletS.HasJazzCashDeposit(ctx, ref)
	require.NoError(t, err)
	require.False(t, credited)

	// The worker owns this payment, so the handler must not start the live poller.
	require.Never(t, func() bool {
		polled, pollErr := svc.q.GetTransactionByTxnRefNo(ctx, ref)
		return pollErr != nil || polled.IsPolling.Bool
	}, 300*time.Millisecond, 20*time.Millisecond)

	// A late gateway failure must not turn the uncredited payment into SUCCESS or FAILED.
	svc.gatewayClient = scriptedGateway{status: gateway.StatusFailed, code: "999"}
	result, err := svc.GetTransactionStatus(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, PaymentStatusPending, result.Status)
	require.Contains(t, svc.StalePendingRefNos(ctx), ref)

	// Once credits work again, the queued retry and a repeat of it credit exactly once.
	svc.creditWalletHook = nil
	for range 2 {
		require.NoError(t, svc.ReconcileTransaction(ctx, ref, worker.jobs[0].Attempt))
		requireCreditedOnce(t, pool, svc, userID, ref)
	}
	for range 2 {
		result, err = svc.InitiatePayment(ctx, req)
		require.NoError(t, err)
		require.Equal(t, PaymentStatusSuccess, result.Status)
	}
	requireCreditedOnce(t, pool, svc, userID, ref)
}

// The gateway confirms the payment but the credit rolls back, so the row is still PENDING.
func TestPaidButUncreditedStatusCheckIsCreditPending(t *testing.T) {
	pool := openPaymentTestPool(t)
	// Older than 180s, when an unpaid top-up would be reported as timed out.
	userID, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
	ctx := auth.WithUser(context.Background(), userID, "STUDENT")
	svc := newPaymentTestService(t, pool)
	svc.configS = config_management.NewService(pool)
	require.NoError(t, svc.configS.Initialize(ctx))
	svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}
	svc.creditWalletHook = func(context.Context, pgx.Tx, uuid.UUID, int64, string) error {
		return errors.New("simulated credit failure")
	}

	result, err := svc.GetTransactionStatus(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, PaymentStatusPending, result.Status)
	require.True(t, result.CreditPending)
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, ref))
	require.Contains(t, svc.StalePendingRefNos(ctx), ref)

	// A new top-up is still refused while the earlier one is paid but uncredited.
	_, err = svc.InitiatePayment(ctx, topUpRequest(PaymentMethodMWallet))
	require.ErrorContains(t, err, ErrTransactionUpdate.Message)
	var records int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM giki_wallet.gateway_transactions WHERE user_id = $1`, userID).Scan(&records))
	require.Equal(t, 1, records)

	svc.creditWalletHook = nil
	result, err = svc.GetTransactionStatus(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, PaymentStatusSuccess, result.Status)
	require.False(t, result.CreditPending)
	requireCreditedOnce(t, pool, svc, userID, ref)
}

// failCreditInSQL aborts the database transaction, as a real failed statement would.
func failCreditInSQL(ctx context.Context, tx pgx.Tx, _ uuid.UUID, _ int64, _ string) error {
	_, err := tx.Exec(ctx, `SELECT 1/0`)
	return err
}

// countingGateway answers inquiries with a fixed status and counts charges.
type countingGateway struct {
	scriptedGateway
	charges atomic.Int32
}

func (g *countingGateway) SubmitMWallet(context.Context, gateway.MWalletInitiateRequest) (*gateway.MWalletInitiateResponse, error) {
	g.charges.Add(1)
	return &gateway.MWalletInitiateResponse{Status: gateway.StatusPending}, nil
}

func TestVerifiedPaymentSurvivesCreditRollback(t *testing.T) {
	for _, initial := range []string{"FAILED", "PENDING"} {
		t.Run(initial, func(t *testing.T) {
			pool := openPaymentTestPool(t)
			userID, ref := seedPayment(t, pool, initial, 10*time.Minute)
			ctx := auth.WithUser(context.Background(), userID, "STUDENT")
			gw := &countingGateway{scriptedGateway: scriptedGateway{status: gateway.StatusSuccess, code: "000"}}
			newService := func(pool *pgxpool.Pool) *Service {
				svc := newPaymentTestService(t, pool)
				svc.gatewayClient = gw
				svc.workerS = nil
				svc.configS = config_management.NewService(pool)
				require.NoError(t, svc.configS.Initialize(ctx))
				return svc
			}
			svc := newService(pool)
			svc.creditWalletHook = failCreditInSQL
			row, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
			require.NoError(t, err)
			retry := TopUpRequest{IdempotencyKey: row.IdempotencyKey, Amount: testPaymentPaisa / 100, Method: PaymentMethodMWallet}

			requirePaidUncredited := func(result *TopUpResult, err error) {
				t.Helper()
				require.NoError(t, err)
				require.Equal(t, PaymentStatusPending, result.Status)
				require.True(t, result.CreditPending)
				stored, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
				require.NoError(t, err)
				require.True(t, isPaidCreditPending(stored))
				deposits, err := countJazzCashDepositHeaders(ctx, pool, ref)
				require.NoError(t, err)
				require.Zero(t, deposits)
				require.Contains(t, svc.StalePendingRefNos(ctx), ref)
			}
			requirePaidUncredited(svc.InitiatePayment(ctx, retry))

			// Late negative answers reach every writer while credits still fail.
			for _, late := range []scriptedGateway{
				{status: gateway.StatusFailed, code: "999"},
				{status: gateway.StatusPending, code: "157"},
				{status: gateway.StatusUnknown, code: "888"},
				{err: errors.New("timeout")},
			} {
				gw.scriptedGateway = late
				if late.err == nil {
					_, err = svc.finalizeGatewayStatus(ctx, ref, late.status, "", late.code, "", nil)
					require.ErrorIs(t, err, errCreditPending)
					updated, err := svc.q.UpdateGatewayTransactionStatus(ctx, paymentdb.UpdateGatewayTransactionStatusParams{
						Status: paymentdb.CurrentStatus(GatewayStatusToPaymentStatus(late.status)), TxnRefNo: ref,
					})
					require.NoError(t, err)
					require.Zero(t, updated)
				}
				requirePaidUncredited(svc.GetTransactionStatus(ctx, ref))
				requirePaidUncredited(svc.InitiatePayment(ctx, retry))
			}

			// A new key must not charge the user again, even beside a newer pending top-up.
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			insertGatewayTxn(t, ctx, tx, userID, "TXN-"+uuid.NewString(), "PENDING", 10000)
			require.NoError(t, tx.Commit(ctx))
			_, err = svc.InitiatePayment(ctx, topUpRequest(PaymentMethodMWallet))
			require.ErrorContains(t, err, ErrTransactionUpdate.Message)

			// Restart: a new pool and service, with only the database to go on.
			restartedPool := openPaymentTestPool(t)
			restarted := newService(restartedPool)
			gw.scriptedGateway = scriptedGateway{status: gateway.StatusFailed, code: "999"}
			require.Contains(t, restarted.StalePendingRefNos(ctx), ref)
			var wg sync.WaitGroup
			errs := make(chan error, 12)
			for i := range 12 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					var err error
					switch i % 3 {
					case 0:
						err = restarted.ReconcileTransaction(ctx, ref, 1)
					case 1:
						_, err = restarted.InitiatePayment(ctx, retry)
					case 2:
						_, err = restarted.finalizeGatewayStatus(ctx, ref, gateway.StatusFailed, "", "999", "", nil)
					}
					errs <- err
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				require.NoError(t, err)
			}

			result, err := restarted.InitiatePayment(ctx, retry)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusSuccess, result.Status)
			requireCreditedOnce(t, restartedPool, restarted, userID, ref)
			require.NotContains(t, restarted.StalePendingRefNos(ctx), ref)
			require.Zero(t, gw.charges.Load())
		})
	}
}

func TestPaidCardSurvivesCreditRollback(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
	_, err := pool.Exec(ctx, `UPDATE giki_wallet.gateway_transactions SET payment_method = 'CARD' WHERE txn_ref_no = $1`, ref)
	require.NoError(t, err)
	svc := newPaymentTestService(t, pool)
	complete := func(status gateway.Status, code string) *TopUpResult {
		t.Helper()
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		result, err := svc.CompleteCardPayment(ctx, tx, &gateway.CardCallback{TxnRefNo: ref, Status: status, ResponseCode: code}, uuid.New())
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
		return result
	}

	svc.creditWalletHook = failCreditInSQL
	for _, callback := range []struct {
		status gateway.Status
		code   string
	}{{gateway.StatusSuccess, "000"}, {gateway.StatusFailed, "999"}} {
		result := complete(callback.status, callback.code)
		require.Equal(t, PaymentStatusPending, result.Status)
		require.True(t, result.CreditPending)
		require.Contains(t, svc.StalePendingRefNos(ctx), ref)
	}
	_, err = svc.initiateCardPayment(ctx, ref)
	require.ErrorContains(t, err, "already paid")

	svc.creditWalletHook = nil
	require.Equal(t, PaymentStatusSuccess, complete(gateway.StatusFailed, "999").Status)
	require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
	requireCreditedOnce(t, pool, svc, userID, ref)
}

// The user's own retry with the same key can also finish the credit.
func TestUserRetryCreditsPaidTopUpOnce(t *testing.T) {
	pool := openPaymentTestPool(t)
	userID, ref := seedPayment(t, pool, "SUCCESS", 0)
	ctx := auth.WithUser(context.Background(), userID, "STUDENT")
	svc := newPaymentTestService(t, pool)
	row, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
	require.NoError(t, err)
	req := TopUpRequest{IdempotencyKey: row.IdempotencyKey, Amount: testPaymentPaisa / 100, Method: PaymentMethodMWallet}

	for range 2 {
		result, err := svc.InitiatePayment(ctx, req)
		require.NoError(t, err)
		require.Equal(t, PaymentStatusSuccess, result.Status)
		requireCreditedOnce(t, pool, svc, userID, ref)
	}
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

// A credit that creates the system wallet must undo that too when it rolls back.
func TestRolledBackCreditRemovesNewSystemWallet(t *testing.T) {
	pool := openPaymentTestPool(t)
	userID, ref := seedPayment(t, pool, "PENDING", 0)
	svc := newPaymentTestService(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	// The wallet is shared by every test, so move any existing one aside in this transaction only.
	_, err = tx.Exec(ctx, `UPDATE giki_wallet.wallets SET name = 'moved-' || id
		WHERE name = 'GIKI Wallet' AND type = 'SYS_LIABILITY'`)
	require.NoError(t, err)
	require.NoError(t, svc.creditWalletFromPayment(ctx, tx, userID, testPaymentPaisa, ref))

	var newWalletID uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `SELECT id FROM giki_wallet.wallets
		WHERE name = 'GIKI Wallet' AND type = 'SYS_LIABILITY'`).Scan(&newWalletID))
	require.NoError(t, tx.Rollback(ctx))

	var wallets int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM giki_wallet.wallets
		WHERE id = $1 OR user_id = $2`, newWalletID, userID).Scan(&wallets))
	require.Zero(t, wallets)
	deposits, err := countJazzCashDepositHeaders(ctx, pool, ref)
	require.NoError(t, err)
	require.Zero(t, deposits)
}
