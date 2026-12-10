package payment

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openPaymentTestPoolMaxConns(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	cfg.MinConns = 0

	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))

	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	_, err = walletSvc.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
	return pool
}

type blockingInquiryGateway struct {
	once           sync.Once
	inquiryEntered chan struct{}
	releaseInquiry chan struct{}
	releaseOnce    sync.Once
}

func newBlockingInquiryGateway() *blockingInquiryGateway {
	return &blockingInquiryGateway{
		inquiryEntered: make(chan struct{}, 1),
		releaseInquiry: make(chan struct{}),
	}
}

func (g *blockingInquiryGateway) release() {
	g.releaseOnce.Do(func() { close(g.releaseInquiry) })
}

func (g *blockingInquiryGateway) SubmitMWallet(context.Context, gateway.MWalletInitiateRequest) (*gateway.MWalletInitiateResponse, error) {
	return nil, errors.New("not implemented")
}

func (g *blockingInquiryGateway) InitiateCard(context.Context, gateway.CardInitiateRequest) (*gateway.CardInitiateResponse, error) {
	return nil, errors.New("not implemented")
}

func (g *blockingInquiryGateway) Inquiry(ctx context.Context, _ gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	g.once.Do(func() {
		select {
		case g.inquiryEntered <- struct{}{}:
		default:
		}
	})
	select {
	case <-g.releaseInquiry:
		return &gateway.InquiryResponse{
			Status:              gateway.StatusSuccess,
			ResponseCode:        "000",
			PaymentResponseCode: "000",
			Message:             "ok",
			RRN:                 "rrn",
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *blockingInquiryGateway) ParseAndVerifyCardCallback(context.Context, map[string]string) (*gateway.CardCallback, error) {
	return nil, errors.New("not implemented")
}

func TestStartPollingForTransaction_DoesNotHoldPoolConnectionDuringInquiry(t *testing.T) {
	pool := openPaymentTestPoolMaxConns(t, 1)
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")[:24]
	txnRefNo := "TXN-POLL-CONN-" + token

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	userID := insertPaymentTestUser(t, ctx, tx, token)
	insertGatewayTxn(t, ctx, tx, userID, txnRefNo, "PENDING", 5000)
	require.NoError(t, tx.Commit(ctx))

	blockingGW := newBlockingInquiryGateway()
	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = blockingGW
	svc.rateLimiter = NewRateLimiter(10)

	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.startPollingForTransaction(txnRefNo)
	}()

	require.Eventually(t, func() bool {
		var polling bool
		err := pool.QueryRow(ctx, `SELECT is_polling FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&polling)
		return err == nil && polling
	}, 5*time.Second, 50*time.Millisecond, "polling lease should be acquired")

	waitCtx, waitCancel := context.WithTimeout(ctx, 8*time.Second)
	defer waitCancel()
	waitForInquiry := make(chan struct{})
	go func() {
		select {
		case <-blockingGW.inquiryEntered:
			close(waitForInquiry)
		case <-waitCtx.Done():
		}
	}()
	select {
	case <-waitForInquiry:
	case <-waitCtx.Done():
		t.Fatal("poller should reach a blocked gateway inquiry")
	}

	queryCtx, queryCancel := context.WithTimeout(ctx, 3*time.Second)
	defer queryCancel()
	var one int
	require.NoError(t, pool.QueryRow(queryCtx, `SELECT 1`).Scan(&one), "independent query should not block while poller waits on gateway")
	require.Equal(t, 1, one)

	q := paymentdb.New(pool)
	acquiredBefore, err := q.GetTransactionByTxnRefNo(ctx, txnRefNo)
	require.NoError(t, err)
	require.True(t, acquiredBefore.IsPolling.Bool)
	require.True(t, acquiredBefore.PollingOwnerID.Valid)

	blockingGW.release()

	require.Eventually(t, func() bool {
		var polling bool
		err := pool.QueryRow(ctx, `SELECT is_polling FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, txnRefNo).Scan(&polling)
		return err == nil && !polling
	}, 10*time.Second, 100*time.Millisecond, "polling lease should be cleared after terminal finalize")

	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("poller goroutine did not exit after releasing inquiry")
	}

	require.Equal(t, "SUCCESS", gatewayTxnStatus(t, ctx, pool, txnRefNo))
}
