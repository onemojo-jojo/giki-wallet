package payment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openPaymentTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set (use a disposable local PostgreSQL database with migrations applied)")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))

	// System wallets are created lazily in production; seed for wallet credit paths.
	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	_, err = walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
	return pool
}

func insertPaymentTestUser(t *testing.T, ctx context.Context, db pgx.Tx, token string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := db.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type, is_active, is_verified)
		VALUES ($1, $2, $3, 'test-hash', 'STUDENT', true, true)
		RETURNING id
	`, "Payment Test", "pay-test-"+token+"@example.test", token[:20]).Scan(&id)
	require.NoError(t, err)
	return id
}

func insertGatewayTxn(t *testing.T, ctx context.Context, db pgx.Tx, userID uuid.UUID, txnRefNo string, status string, amount int64) {
	t.Helper()
	_, err := db.Exec(ctx, `
		INSERT INTO giki_wallet.gateway_transactions
			(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount, is_polling)
		VALUES ($1, $2, $3, $4, 'MWALLET', $5, $6, false)
	`, userID, uuid.New(), "bill-"+txnRefNo, txnRefNo, status, amount)
	require.NoError(t, err)
}

func newPaymentTestService(t *testing.T, pool *pgxpool.Pool) *Service {
	t.Helper()
	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	return &Service{
		q:       paymentdb.New(pool),
		walletS: walletSvc,
		dbPool:  pool,
	}
}

func gatewayTxnStatus(t *testing.T, ctx context.Context, pool *pgxpool.Pool, txnRefNo string) string {
	t.Helper()
	var status string
	err := pool.QueryRow(ctx, `SELECT status FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&status)
	require.NoError(t, err)
	return status
}

func TestFinalizeGatewayStatus_AtomicRollbackOnCreditFailure(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-ROLLBACK-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 50000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.creditWalletHook = func(context.Context, pgx.Tx, uuid.UUID, int64, string) error {
		return errors.New("simulated credit failure")
	}

	_, finalizeErr := svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.Error(t, finalizeErr)
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))

	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.False(t, credited)
}

func TestFinalizeGatewayStatus_SuccessCommitsStatusAndDeposit(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-OK-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 75000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	terminal, finalizeErr := svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, finalizeErr)
	require.True(t, terminal)
	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))

	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, credited)

	bal, err := svc.walletS.GetUserBalance(ctx, userID)
	require.NoError(t, err)
	require.InDelta(t, 750.0, bal.Balance, 0.001)
}

func TestRecoverMissingWalletCredit_OrphanSUCCESS(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-ORPHAN-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "SUCCESS", 120000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	credited, err := svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.False(t, credited)

	require.NoError(t, svc.recoverMissingWalletCredit(ctx, txnRefNo, 1))

	credited, err = svc.walletS.HasJazzCashDeposit(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, credited)

	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestRecoverMissingWalletCredit_ExactlyOnce(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-ONCE-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "SUCCESS", 10000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)

	require.NoError(t, svc.recoverMissingWalletCredit(ctx, txnRefNo, 1))

	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errCh <- svc.recoverMissingWalletCredit(ctx, txnRefNo, 1)
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		require.NoError(t, e)
	}

	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestRecoverMissingWalletCredit_AlreadyCreditedNoOp(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-HASCREDIT-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 25000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	_, err = svc.finalizeGatewayStatus(ctx, txnRefNo, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, err)

	require.NoError(t, svc.recoverMissingWalletCredit(ctx, txnRefNo, 1))

	count, err := countJazzCashDepositHeaders(ctx, pool, txnRefNo)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestGetSuccessfulGatewayMissingDepositRefNos_Sweep(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	q := paymentdb.New(pool)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	orphanRef := "TXN-SWEEP-" + token
	creditedRef := "TXN-SWEEP-CRED-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, orphanRef, "SUCCESS", 1000)
	insertGatewayTxn(t, ctx, tx, userID, creditedRef, "PENDING", 2000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	_, err = svc.finalizeGatewayStatus(ctx, creditedRef, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, err)

	refs, err := q.GetSuccessfulGatewayMissingDepositRefNos(ctx)
	require.NoError(t, err)
	require.Contains(t, refs, orphanRef)
	require.NotContains(t, refs, creditedRef)
}

func TestPollTransactionOnce_KeepsPollingOnFinalizeError(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-POLL-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))

	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = testStubGateway{}
	svc.rateLimiter = NewRateLimiter(100)
	svc.creditWalletHook = func(context.Context, pgx.Tx, uuid.UUID, int64, string) error {
		return fmt.Errorf("simulated credit failure")
	}

	q := paymentdb.New(pool)
	acquired, err := q.UpdatePollingStatus(ctx, txnRefNo)
	require.NoError(t, err)
	done := svc.pollTransactionOnce(ctx, txnRefNo, acquired.PollingOwnerID)
	require.False(t, done, "poller should continue when finalize fails")
	require.Equal(t, "PENDING", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}

func countJazzCashDepositHeaders(ctx context.Context, pool *pgxpool.Pool, ref string) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM giki_wallet.transactions
		WHERE type = 'JAZZCASH_DEPOSIT' AND reference_id = $1
	`, ref).Scan(&n)
	return n, err
}

type testStubGateway struct{}

func (testStubGateway) SubmitMWallet(context.Context, gateway.MWalletInitiateRequest) (*gateway.MWalletInitiateResponse, error) {
	return nil, errors.New("not implemented")
}
func (testStubGateway) InitiateCard(context.Context, gateway.CardInitiateRequest) (*gateway.CardInitiateResponse, error) {
	return nil, errors.New("not implemented")
}
func (testStubGateway) Inquiry(_ context.Context, req gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	return &gateway.InquiryResponse{
		Status:              gateway.StatusSuccess,
		ResponseCode:        "000",
		PaymentResponseCode: "000",
		Message:             "ok",
		RRN:                 "rrn",
	}, nil
}
func (testStubGateway) ParseAndVerifyCardCallback(context.Context, map[string]string) (*gateway.CardCallback, error) {
	return nil, errors.New("not implemented")
}
