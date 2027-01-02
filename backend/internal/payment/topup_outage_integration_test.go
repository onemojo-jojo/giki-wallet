package payment

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/config_management"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// outageGateway stands in for JazzCash and counts every call.
type outageGateway struct {
	status gateway.Status
	calls  int
}

func (g *outageGateway) SubmitMWallet(context.Context, gateway.MWalletInitiateRequest) (*gateway.MWalletInitiateResponse, error) {
	g.calls++
	return &gateway.MWalletInitiateResponse{Status: gateway.StatusPending}, nil
}

func (g *outageGateway) InitiateCard(context.Context, gateway.CardInitiateRequest) (*gateway.CardInitiateResponse, error) {
	g.calls++
	return &gateway.CardInitiateResponse{}, nil
}

func (g *outageGateway) Inquiry(context.Context, gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	g.calls++
	return &gateway.InquiryResponse{Status: g.status}, nil
}

func (g *outageGateway) ParseAndVerifyCardCallback(_ context.Context, form map[string]string) (*gateway.CardCallback, error) {
	g.calls++
	return &gateway.CardCallback{TxnRefNo: form["pp_TxnRefNo"]}, nil
}

type outageFixture struct {
	pool    *pgxpool.Pool
	gateway *outageGateway
	service *Service
	config  *config_management.Service
	userID  uuid.UUID
	ctx     context.Context
}

func newOutageFixture(t *testing.T) *outageFixture {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	f := &outageFixture{pool: pool, gateway: &outageGateway{status: gateway.StatusPending}, config: config_management.NewService(pool)}
	require.NoError(t, f.config.Initialize(ctx))
	f.setBanner(t, "false")
	t.Cleanup(func() { f.setBanner(t, "false") })

	id := strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type)
		VALUES ('Outage Test', $1, $2, 'test-hash', 'STUDENT') RETURNING id
	`, "outage-"+id+"@example.test", id[:15]).Scan(&f.userID))
	t.Cleanup(func() {
		for _, sql := range []string{
			`WITH txns AS (
				SELECT DISTINCT l.transaction_id AS id FROM giki_wallet.ledger l
				JOIN giki_wallet.wallets w ON w.id = l.wallet_id WHERE w.user_id = $1
			), entries AS (
				DELETE FROM giki_wallet.ledger WHERE transaction_id IN (SELECT id FROM txns)
			) DELETE FROM giki_wallet.transactions WHERE id IN (SELECT id FROM txns)`,
			`DELETE FROM giki_wallet.payment_audit_log WHERE txn_ref_no IN (
				SELECT txn_ref_no FROM giki_wallet.gateway_transactions WHERE user_id = $1)`,
			`DELETE FROM giki_wallet.gateway_transactions WHERE user_id = $1`,
			`DELETE FROM giki_wallet.wallets WHERE user_id = $1`,
			`DELETE FROM giki_wallet.users WHERE id = $1`,
		} {
			_, err := pool.Exec(ctx, sql, f.userID)
			require.NoError(t, err)
		}
	})

	f.service = f.newService(f.config)
	f.ctx = auth.WithUser(ctx, f.userID, "STUDENT")
	return f
}

func (f *outageFixture) newService(config *config_management.Service) *Service {
	return NewService(f.pool, f.gateway, wallet.NewService(f.pool, "integration-test-ledger-secret"), NewRateLimiter(1), config, "http://app.test", nil)
}

func (f *outageFixture) setBanner(t *testing.T, value string) {
	t.Helper()
	require.NoError(t, f.config.UpdateConfig(context.Background(), config_management.JazzCashDownBannerKey, value))
}

func (f *outageFixture) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	require.NoError(t, f.pool.QueryRow(context.Background(), query, f.userID).Scan(&n))
	return n
}

func (f *outageFixture) records(t *testing.T) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*)::int FROM giki_wallet.gateway_transactions WHERE user_id = $1`)
}

// requireCreditedOnce checks the ledger holds exactly one balanced Rs. 100 deposit.
func (f *outageFixture) requireCreditedOnce(t *testing.T) {
	t.Helper()
	require.Equal(t, 1, f.count(t, `SELECT COUNT(*)::int FROM giki_wallet.ledger l
		JOIN giki_wallet.wallets w ON w.id = l.wallet_id WHERE w.user_id = $1 AND l.amount = 10000 AND l.balance_after = 10000`))
	require.Equal(t, 0, f.count(t, `SELECT SUM(amount)::int FROM giki_wallet.ledger WHERE transaction_id IN (
		SELECT l.transaction_id FROM giki_wallet.ledger l JOIN giki_wallet.wallets w ON w.id = l.wallet_id WHERE w.user_id = $1)`))
}

// pausedCount reads the counter through a registry, as Prometheus does.
func pausedCount(t *testing.T) float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(topUpsPaused)
	families, err := registry.Gather()
	require.NoError(t, err)
	return families[0].GetMetric()[0].GetCounter().GetValue()
}

func topUpRequest(method PaymentMethod) TopUpRequest {
	return TopUpRequest{IdempotencyKey: uuid.New(), Amount: 100, Method: method, PhoneNumber: "03001234567", CNICLast6: "123456"}
}

func TestNewTopUpRefusedDuringOutagePostgreSQL(t *testing.T) {
	for _, method := range []PaymentMethod{PaymentMethodMWallet, PaymentMethodCard} {
		t.Run(string(method), func(t *testing.T) {
			f := newOutageFixture(t)
			f.setBanner(t, "true")
			req := topUpRequest(method)
			body, err := json.Marshal(req)
			require.NoError(t, err)

			paused := pausedCount(t)
			rec := httptest.NewRecorder()
			NewHandler(f.service, nil).TopUp(rec, httptest.NewRequest(http.MethodPost, "/payment/topup", strings.NewReader(string(body))).WithContext(f.ctx))
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Contains(t, rec.Body.String(), `"code":"TOPUPS_UNAVAILABLE"`)
			require.Equal(t, paused+1, pausedCount(t))
			require.Zero(t, f.records(t))
			require.Zero(t, f.gateway.calls)

			// The refused key was never stored, so the same request works once the banner is off.
			f.setBanner(t, "false")
			result, err := f.service.InitiatePayment(f.ctx, req)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusPending, result.Status)
			require.Equal(t, 1, f.records(t))
			require.Equal(t, paused+1, pausedCount(t))
		})
	}
}

func TestNewTopUpRefusedWhenOutageSettingUnreadablePostgreSQL(t *testing.T) {
	f := newOutageFixture(t)
	closedPool, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	require.NoError(t, err)
	closedPool.Close()

	paused := pausedCount(t)
	_, err = f.newService(config_management.NewService(closedPool)).InitiatePayment(f.ctx, topUpRequest(PaymentMethodMWallet))
	require.ErrorContains(t, err, ErrDatabaseQuery.Message)
	require.Equal(t, paused, pausedCount(t), "a fault is not a planned pause")
	require.Zero(t, f.records(t))
	require.Zero(t, f.gateway.calls)
}

func TestSubmittedPaymentResolvesDuringOutagePostgreSQL(t *testing.T) {
	resolvers := map[string]func(*testing.T, *outageFixture, TopUpRequest, string){
		"retry of the same key": func(t *testing.T, f *outageFixture, req TopUpRequest, _ string) {
			result, err := f.service.InitiatePayment(f.ctx, req)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusSuccess, result.Status)
		},
		"status check": func(t *testing.T, f *outageFixture, _ TopUpRequest, ref string) {
			result, err := f.service.GetTransactionStatus(f.ctx, ref)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusSuccess, result.Status)
		},
		"background poll": func(t *testing.T, f *outageFixture, _ TopUpRequest, ref string) {
			require.True(t, f.service.pollTransactionOnce(f.ctx, ref))
		},
		"reconciliation": func(t *testing.T, f *outageFixture, _ TopUpRequest, ref string) {
			require.NoError(t, f.service.ReconcileTransaction(f.ctx, ref, 1))
		},
	}
	for name, resolve := range resolvers {
		t.Run(name, func(t *testing.T) {
			f := newOutageFixture(t)
			req := topUpRequest(PaymentMethodMWallet)
			started, err := f.service.InitiatePayment(f.ctx, req)
			require.NoError(t, err)
			f.setBanner(t, "true")

			// Still undecided at the gateway: the retry reports pending, not an outage or a failure.
			retry, err := f.service.InitiatePayment(f.ctx, req)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusPending, retry.Status)
			require.Equal(t, started.TxnRefNo, retry.TxnRefNo)

			// Refusing a different top-up must leave the pending one alone.
			_, err = f.service.InitiatePayment(f.ctx, topUpRequest(PaymentMethodMWallet))
			require.ErrorIs(t, err, ErrTopUpsUnavailable)

			f.gateway.status = gateway.StatusSuccess
			resolve(t, f, req, started.TxnRefNo)
			f.requireCreditedOnce(t)

			retry, err = f.service.InitiatePayment(f.ctx, req)
			require.NoError(t, err)
			require.Equal(t, PaymentStatusSuccess, retry.Status)
			f.requireCreditedOnce(t)
			require.Equal(t, 1, f.records(t))
		})
	}
}

func TestReusedKeyWithChangedDetailsRefusedPostgreSQL(t *testing.T) {
	changes := map[string]func(context.Context, *TopUpRequest) context.Context{
		"amount":         func(ctx context.Context, req *TopUpRequest) context.Context { req.Amount = 200; return ctx },
		"one paisa more": func(ctx context.Context, req *TopUpRequest) context.Context { req.Amount = 100.01; return ctx },
		"method": func(ctx context.Context, req *TopUpRequest) context.Context {
			req.Method = PaymentMethodCard
			return ctx
		},
		"another user": func(ctx context.Context, _ *TopUpRequest) context.Context {
			return auth.WithUser(ctx, uuid.New(), "STUDENT")
		},
	}
	for name, change := range changes {
		for _, banner := range []string{"true", "false"} {
			t.Run(name+"/banner "+banner, func(t *testing.T) {
				f := newOutageFixture(t)
				original := topUpRequest(PaymentMethodMWallet)
				started, err := f.service.InitiatePayment(f.ctx, original)
				require.NoError(t, err)
				f.setBanner(t, banner)

				changed := original
				ctx := change(f.ctx, &changed)
				callsBefore := f.gateway.calls
				result, err := f.service.InitiatePayment(ctx, changed)
				require.ErrorIs(t, err, ErrDuplicateIdempotencyKey)
				require.Nil(t, result)
				require.Equal(t, callsBefore, f.gateway.calls)
				require.Equal(t, 1, f.records(t))

				f.gateway.status = gateway.StatusSuccess
				retry, err := f.service.InitiatePayment(f.ctx, original)
				require.NoError(t, err)
				require.Equal(t, started.TxnRefNo, retry.TxnRefNo)
				require.Equal(t, PaymentStatusSuccess, retry.Status)
				f.requireCreditedOnce(t)
			})
		}
	}
}

// The key is stored by another request between this one's lookup and insert.
func TestConcurrentKeyConflictChecksDetailsPostgreSQL(t *testing.T) {
	for _, tc := range []struct {
		name        string
		storedPaisa int64
		wantErr     error
		wantCalls   int
	}{
		{"changed amount", 20000, ErrDuplicateIdempotencyKey, 0},
		{"genuine retry", 10000, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutageFixture(t)
			req := topUpRequest(PaymentMethodMWallet)
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()

			tx, err := f.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			var blocker int32
			require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			ref := "T" + req.IdempotencyKey.String()[:18]
			_, err = tx.Exec(ctx, `INSERT INTO giki_wallet.gateway_transactions
				(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount)
				VALUES ($1, $2, $3, $3, 'MWALLET', 'PENDING', $4)`, f.userID, req.IdempotencyKey, ref, tc.storedPaisa)
			require.NoError(t, err)

			type outcome struct {
				result *TopUpResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := f.service.InitiatePayment(ctx, req)
				done <- outcome{result, err}
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				err := f.pool.QueryRow(ctx, `SELECT EXISTS (
					SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
				return err == nil && waiting
			}, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, tx.Commit(ctx))

			got := <-done
			if tc.wantErr != nil {
				require.ErrorIs(t, got.err, tc.wantErr)
			} else {
				require.NoError(t, got.err)
				require.Equal(t, ref, got.result.TxnRefNo)
			}
			require.Equal(t, tc.wantCalls, f.gateway.calls)
			require.Equal(t, 1, f.records(t))
		})
	}
}

func TestCardCallbackCreditsDuringOutagePostgreSQL(t *testing.T) {
	f := newOutageFixture(t)
	started, err := f.service.InitiatePayment(f.ctx, topUpRequest(PaymentMethodCard))
	require.NoError(t, err)
	f.setBanner(t, "true")
	f.gateway.status = gateway.StatusSuccess

	for attempt := range 2 { // a repeated callback must not credit twice
		req := httptest.NewRequest(http.MethodPost, "/booking/payment/response", strings.NewReader(url.Values{"pp_TxnRefNo": {started.TxnRefNo}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		NewHandler(f.service, nil).CardCallBack(rec, req)
		if attempt == 0 {
			require.Equal(t, "http://app.test/payment/success?txn="+started.TxnRefNo, rec.Header().Get("Location"))
		}
		f.requireCreditedOnce(t)
	}
}

// A lost first response leaves a card payment without its page. Only a retry that JazzCash
// confirms is still pending may open that same page again.
func TestCardRetryReturnsPaymentPagePostgreSQL(t *testing.T) {
	start := func(t *testing.T) (*outageFixture, TopUpRequest, *TopUpResult) {
		f := newOutageFixture(t)
		req := topUpRequest(PaymentMethodCard)
		started, err := f.service.InitiatePayment(f.ctx, req)
		require.NoError(t, err)
		require.Equal(t, "/api/payment/page/"+started.TxnRefNo, started.PaymentPageURL)
		return f, req, started
	}
	retry := func(t *testing.T, f *outageFixture, req TopUpRequest) *TopUpResult {
		result, err := f.service.InitiatePayment(f.ctx, req)
		require.NoError(t, err)
		require.Equal(t, 1, f.records(t))
		return result
	}
	exec := func(t *testing.T, f *outageFixture, set string) {
		_, err := f.pool.Exec(f.ctx, `UPDATE giki_wallet.gateway_transactions SET `+set+` WHERE user_id = $1`, f.userID)
		require.NoError(t, err)
	}

	t.Run("pending, then paid", func(t *testing.T) {
		f, req, started := start(t)
		again := retry(t, f, req)
		require.Equal(t, started.TxnRefNo, again.TxnRefNo)
		require.Equal(t, started.PaymentPageURL, again.PaymentPageURL)

		f.gateway.status = gateway.StatusSuccess
		for range 2 {
			paid := retry(t, f, req)
			require.Equal(t, PaymentStatusSuccess, paid.Status)
			require.Empty(t, paid.PaymentPageURL)
			f.requireCreditedOnce(t)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		f, req, _ := start(t)
		f.gateway.status = gateway.StatusUnknown
		require.Empty(t, retry(t, f, req).PaymentPageURL)

		// An old UNKNOWN is shown as PENDING, which is still no proof that it is unpaid.
		exec(t, f, `created_at = NOW() - INTERVAL '10 minutes'`)
		old := retry(t, f, req)
		require.Equal(t, PaymentStatusPending, old.Status)
		require.Empty(t, old.PaymentPageURL)
	})

	t.Run("already failed", func(t *testing.T) {
		f, req, _ := start(t)
		exec(t, f, `status = 'FAILED'`)
		require.Empty(t, retry(t, f, req).PaymentPageURL)
	})

	t.Run("paid but not credited", func(t *testing.T) {
		f, req, started := start(t)
		// The credit lands after the retry has read the row but before it answers.
		existing, err := f.service.q.GetTransactionByTxnRefNo(f.ctx, started.TxnRefNo)
		require.NoError(t, err)
		exec(t, f, `gateway_status_code = 'PAID_CREDIT_PENDING'`)
		result, err := f.service.handleExistingTransaction(f.ctx, existing, f.userID, req)
		require.NoError(t, err)
		require.True(t, result.CreditPending)
		require.Empty(t, result.PaymentPageURL)
	})

	t.Run("mobile wallet", func(t *testing.T) {
		f := newOutageFixture(t)
		req := topUpRequest(PaymentMethodMWallet)
		_, err := f.service.InitiatePayment(f.ctx, req)
		require.NoError(t, err)
		require.Empty(t, retry(t, f, req).PaymentPageURL)
	})
}
