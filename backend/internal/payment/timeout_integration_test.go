package payment

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/config_management"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	payment "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const (
	timeoutTestPoolSize = 3
	timeoutTestAmount   = int64(50000)
)

// paidGateway reports every transaction as paid. onInquiry runs just before it answers,
// which is after the handler's earlier queries and before any money is recorded.
type paidGateway struct {
	gateway.Gateway
	onInquiry func()
}

func (g *paidGateway) Inquiry(context.Context, gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	if g.onInquiry != nil {
		g.onInquiry()
	}
	return &gateway.InquiryResponse{Status: gateway.StatusSuccess, PaymentResponseCode: "121", Message: "Paid"}, nil
}

func (g *paidGateway) ParseAndVerifyCardCallback(_ context.Context, form map[string]string) (*gateway.CardCallback, error) {
	return &gateway.CardCallback{TxnRefNo: form["pp_TxnRefNo"], Status: gateway.StatusSuccess}, nil
}

type timeoutFixture struct {
	service *Service
	gateway *paidGateway
	pool    *pgxpool.Pool // small pool used by the service
	admin   *pgxpool.Pool // separate pool for assertions and locks
	userID  uuid.UUID
	ref     string
}

func newTimeoutFixture(t *testing.T) *timeoutFixture {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	open := func(maxConns int32) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(databaseURL)
		require.NoError(t, err)
		cfg.MaxConns = maxConns
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		require.NoError(t, err)
		t.Cleanup(pool.Close)
		return pool
	}
	f := &timeoutFixture{gateway: &paidGateway{}, pool: open(timeoutTestPoolSize), admin: open(4)}
	token := strings.ReplaceAll(uuid.NewString(), "-", "")
	f.ref = "T" + token[:19]

	require.NoError(t, f.admin.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
		VALUES ('Timeout Test', $1, $2, 'test-hash', 'STUDENT') RETURNING id
	`, "timeout-"+token+"@example.test", token[:20]).Scan(&f.userID))
	_, err := f.admin.Exec(ctx, `
		INSERT INTO giki_wallet.gateway_transactions (user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, amount)
		VALUES ($1, $2, $3, $4, 'CARD', $5)
	`, f.userID, uuid.New(), "B"+token[:19], f.ref, timeoutTestAmount)
	require.NoError(t, err)

	t.Cleanup(func() {
		for _, step := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM giki_wallet.ledger WHERE transaction_id IN (SELECT id FROM giki_wallet.transactions WHERE reference_id = $1)`, f.ref},
			{`DELETE FROM giki_wallet.transactions WHERE reference_id = $1`, f.ref},
			{`DELETE FROM giki_wallet.payment_audit_log WHERE txn_ref_no = $1`, f.ref},
			{`DELETE FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, f.ref},
			{`DELETE FROM giki_wallet.wallets WHERE user_id = $1`, f.userID},
			{`DELETE FROM giki_wallet.users WHERE id = $1`, f.userID},
		} {
			_, err := f.admin.Exec(context.Background(), step.sql, step.arg)
			require.NoError(t, err)
		}
	})

	walletService := wallet.NewService(f.pool, "ledger-secret")
	_, err = walletService.GetSystemWalletByName(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
	f.service = NewService(f.pool, f.gateway, walletService, NewRateLimiter(1), config_management.NewService(f.pool), "https://app.test", nil)
	return f
}

// exhaustPool takes every connection in the service's pool until release is called.
func (f *timeoutFixture) exhaustPool(t *testing.T) (release func()) {
	t.Helper()
	conns := make([]*pgxpool.Conn, 0, timeoutTestPoolSize)
	for range timeoutTestPoolSize {
		conn, err := f.pool.Acquire(context.Background())
		require.NoError(t, err)
		conns = append(conns, conn)
	}
	return func() {
		for _, conn := range conns {
			conn.Release()
		}
	}
}

// blockCredit locks the system wallet row, so the status saves but the credit waits.
func (f *timeoutFixture) blockCredit(t *testing.T) (release func()) {
	t.Helper()
	tx, err := f.admin.Begin(context.Background())
	require.NoError(t, err)
	_, err = tx.Exec(context.Background(), `SELECT id FROM giki_wallet.wallets WHERE name = $1 AND type = $2 FOR UPDATE`,
		string(wallet.GikiWallet), string(wallet.SystemWalletLiability))
	require.NoError(t, err)
	return func() { _ = tx.Rollback(context.Background()) }
}

func (f *timeoutFixture) requireState(t *testing.T, status payment.CurrentStatus, credits int) {
	t.Helper()
	var gotStatus string
	require.NoError(t, f.admin.QueryRow(context.Background(),
		`SELECT status::text FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, f.ref).Scan(&gotStatus))
	require.Equal(t, string(status), gotStatus)

	var entries int
	var credited, balance int64
	require.NoError(t, f.admin.QueryRow(context.Background(), `
		SELECT count(*), COALESCE(sum(l.amount), 0)::bigint, COALESCE(max(l.balance_after), 0)::bigint
		FROM giki_wallet.ledger l JOIN giki_wallet.wallets w ON w.id = l.wallet_id
		WHERE w.user_id = $1`, f.userID).Scan(&entries, &credited, &balance))
	require.Equal(t, credits, entries)
	require.Equal(t, int64(credits)*timeoutTestAmount, credited)
	require.Equal(t, credited, balance, "stored balance and ledger must agree")

	var net int64
	require.NoError(t, f.admin.QueryRow(context.Background(), `
		SELECT COALESCE(sum(l.amount), 0)::bigint FROM giki_wallet.ledger l
		JOIN giki_wallet.transactions t ON t.id = l.transaction_id WHERE t.reference_id = $1`, f.ref).Scan(&net))
	require.Zero(t, net, "ledger entries must balance")
}

func (f *timeoutFixture) callback(deadline time.Duration) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/booking/payment/response", strings.NewReader("pp_TxnRefNo="+f.ref))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler := NewHandler(f.service, nil)
	middleware.RequestDeadline(deadline)(http.HandlerFunc(handler.CardCallBack)).ServeHTTP(rec, req)
	return rec
}

func requireRedirect(t *testing.T, rec *httptest.ResponseRecorder, location string) {
	t.Helper()
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	require.Equal(t, "https://app.test"+location, rec.Header().Get("Location"))
}

func TestCardCallbackCreditsOnceOnSuccess(t *testing.T) {
	f := newTimeoutFixture(t)
	requireRedirect(t, f.callback(time.Minute), "/payment/success?txn="+f.ref)
	f.requireState(t, payment.CurrentStatusSUCCESS, 1)

	// Only the money is asserted for a repeated callback, not where it redirects.
	f.callback(time.Minute)
	f.requireState(t, payment.CurrentStatusSUCCESS, 1)
}

func TestCardCallbackPoolTimeoutStaysPendingAndRecoverable(t *testing.T) {
	f := newTimeoutFixture(t)
	var release func()
	f.gateway.onInquiry = func() { release = f.exhaustPool(t) }

	start := time.Now()
	rec := f.callback(time.Minute)
	release()

	requireRedirect(t, rec, "/payment/pending")
	require.Less(t, time.Since(start), 20*time.Second)
	f.requireState(t, payment.CurrentStatusPENDING, 0)

	f.gateway.onInquiry = nil
	requireRedirect(t, f.callback(time.Minute), "/payment/success?txn="+f.ref)
	f.requireState(t, payment.CurrentStatusSUCCESS, 1)
}

func TestCardCallbackDeadlineRollsBackAndRecordsAudit(t *testing.T) {
	f := newTimeoutFixture(t)
	unblock := f.blockCredit(t)

	rec := f.callback(time.Second)
	unblock()

	requireRedirect(t, rec, "/payment/pending")
	f.requireState(t, payment.CurrentStatusPENDING, 0)
	var recorded bool
	require.NoError(t, f.admin.QueryRow(context.Background(),
		`SELECT process_error IS NOT NULL FROM giki_wallet.payment_audit_log WHERE txn_ref_no = $1`, f.ref).Scan(&recorded))
	require.True(t, recorded, "the audit row must be marked even though the request expired")
}

func TestCardCallbackCommitFailureRedirectsToError(t *testing.T) {
	f := newTimeoutFixture(t)
	ctx := context.Background()
	name := "fail_commit_" + strings.ToLower(f.ref)
	_, err := f.admin.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION public.%[1]s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'commit refused'; END $$;
		CREATE CONSTRAINT TRIGGER %[1]s AFTER UPDATE ON giki_wallet.gateway_transactions
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.txn_ref_no = '%[2]s') EXECUTE FUNCTION public.%[1]s();
	`, name, f.ref))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.admin.Exec(ctx, fmt.Sprintf(`DROP FUNCTION public.%s() CASCADE`, name))
		require.NoError(t, err)
	})

	requireRedirect(t, f.callback(time.Minute), "/payment/error")
	f.requireState(t, payment.CurrentStatusPENDING, 0)
}

// The status and the credit commit separately. A request deadline between them must not
// strand a paid top-up as SUCCESS without a credit.
func TestRequestDeadlineDoesNotSeparateStatusFromCredit(t *testing.T) {
	f := newTimeoutFixture(t)
	unblock := f.blockCredit(t)
	time.AfterFunc(1500*time.Millisecond, unblock)

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	result, err := f.service.GetTransactionStatus(ctx, f.ref)

	require.NoError(t, err)
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.Equal(t, PaymentStatusSuccess, result.Status)
	f.requireState(t, payment.CurrentStatusSUCCESS, 1)
}

func TestFinalizationRetriesPoolTimeout(t *testing.T) {
	f := newTimeoutFixture(t)
	f.gateway.onInquiry = func() { time.AfterFunc(6*time.Second, f.exhaustPool(t)) }

	result, err := f.service.GetTransactionStatus(context.Background(), f.ref)

	require.NoError(t, err)
	require.Equal(t, PaymentStatusSuccess, result.Status)
	f.requireState(t, payment.CurrentStatusSUCCESS, 1)
}

// Documents the gap left for #89: the row can still be SUCCESS without a credit. It must
// not be reported as credited, and the next status check must finish it exactly once.
func TestTimedOutCreditIsReportedPendingAndHealsOnNextCheck(t *testing.T) {
	f := newTimeoutFixture(t)
	f.service.finalizationTimeout = time.Second
	unblock := f.blockCredit(t)

	result, err := f.service.GetTransactionStatus(context.Background(), f.ref)
	unblock()
	require.NoError(t, err)
	require.Equal(t, PaymentStatusPending, result.Status)
	f.requireState(t, payment.CurrentStatusSUCCESS, 0)

	result, err = f.service.GetTransactionStatus(context.Background(), f.ref)
	require.NoError(t, err)
	require.Equal(t, PaymentStatusSuccess, result.Status)
	f.requireState(t, payment.CurrentStatusSUCCESS, 1)
}
