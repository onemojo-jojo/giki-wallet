package payment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/stretchr/testify/require"
)

// submitGateway also answers the MWallet submit call with the scripted result.
type submitGateway struct{ scriptedGateway }

func (g submitGateway) SubmitMWallet(context.Context, gateway.MWalletInitiateRequest) (*gateway.MWalletInitiateResponse, error) {
	return &gateway.MWalletInitiateResponse{Status: g.status, ResponseCode: g.code}, nil
}

// cardGateway verifies any callback and answers its inquiry with the scripted result.
type cardGateway struct {
	scriptedGateway
	ref string
}

func (g cardGateway) ParseAndVerifyCardCallback(context.Context, map[string]string) (*gateway.CardCallback, error) {
	return &gateway.CardCallback{TxnRefNo: g.ref}, nil
}

// Every path that stores a gateway result must require a known failure code for FAILED.
func TestFailedNeedsKnownFailureCode(t *testing.T) {
	ctx := context.Background()
	paths := map[string]func(*testing.T, *Service, scriptedGateway, string){
		"reconcile": func(t *testing.T, svc *Service, _ scriptedGateway, ref string) {
			require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
		},
		"live poller": func(t *testing.T, svc *Service, gw scriptedGateway, ref string) {
			require.Equal(t, gw.code == "004", svc.pollTransactionOnce(ctx, ref), "only a confirmed failure stops the poller")
		},
		"status check": func(t *testing.T, svc *Service, gw scriptedGateway, ref string) {
			result, err := svc.GetTransactionStatus(ctx, ref)
			require.NoError(t, err)
			require.Equal(t, gw.code == "004", result.Status == PaymentStatusFailed)
		},
		"wallet submit": func(t *testing.T, svc *Service, gw scriptedGateway, ref string) {
			svc.gatewayClient = submitGateway{gw}
			row, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
			require.NoError(t, err)
			result, err := svc.initiateMWalletPayment(ctx, row, topUpRequest(PaymentMethodMWallet), row.BillRefID, ref)
			require.NoError(t, err)
			require.Equal(t, gw.code == "004", result.Status == PaymentStatusFailed)
		},
		"card callback": func(t *testing.T, svc *Service, gw scriptedGateway, ref string) {
			_, err := svc.dbPool.Exec(ctx, `UPDATE giki_wallet.gateway_transactions SET payment_method = 'CARD' WHERE txn_ref_no = $1`, ref)
			require.NoError(t, err)
			svc.gatewayClient = cardGateway{gw, ref}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/payment/card/callback", strings.NewReader("pp_TxnRefNo="+ref))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			NewHandler(svc, nil).CardCallBack(rec, req)
			page := "/payment/pending?txn="
			if gw.code == "004" {
				page = "/payment/failed?txn="
			}
			require.Equal(t, page+ref, rec.Header().Get("Location"))
		},
	}
	for name, run := range paths {
		for code, want := range map[string]string{"004": "FAILED", "888": "PENDING", "4XX": "PENDING", "": "PENDING"} {
			t.Run(name+"/"+code, func(t *testing.T) {
				pool := openPaymentTestPool(t)
				userID, ref := seedPayment(t, pool, "PENDING", 4*time.Minute)
				svc := newPaymentTestService(t, pool)
				svc.rateLimiter = NewRateLimiter(1)
				gw := scriptedGateway{status: gateway.StatusFailed, code: code}
				svc.gatewayClient = gw

				run(t, svc, gw, ref)
				require.Equal(t, want, gatewayTxnStatus(t, ctx, pool, ref))
				if want == "FAILED" {
					return
				}
				// Still recoverable, and a later success is credited.
				require.Contains(t, svc.StalePendingRefNos(ctx), ref)
				svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}
				require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
				requireCreditedOnce(t, pool, svc, userID, ref)
			})
		}
	}
}

func TestOnlySuccessReplacesFailed(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "FAILED", 10*time.Minute)
	svc := newPaymentTestService(t, pool)

	for status, code := range map[gateway.Status]string{gateway.StatusPending: "157", gateway.StatusUnknown: "888"} {
		_, err := svc.finalizeGatewayStatus(ctx, ref, status, "", code, "", nil)
		require.NoError(t, err)

		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		_, err = svc.CompleteCardPayment(ctx, tx, &gateway.CardCallback{TxnRefNo: ref, Status: status, ResponseCode: code}, uuid.New())
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))

		updated, err := svc.q.UpdateGatewayTransactionStatus(ctx, paymentdb.UpdateGatewayTransactionStatusParams{
			Status: paymentdb.CurrentStatus(GatewayStatusToPaymentStatus(status)), TxnRefNo: ref,
		})
		require.NoError(t, err)
		require.Zero(t, updated)
		require.Equal(t, "FAILED", gatewayTxnStatus(t, ctx, pool, ref))
	}

	_, err := svc.finalizeGatewayStatus(ctx, ref, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.NoError(t, err)
	requireCreditedOnce(t, pool, svc, userID, ref)
}

func TestOverdueStatusCheckDoesNotInviteSecondPayment(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	_, ref := seedPayment(t, pool, "PENDING", 5*time.Minute)
	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = scriptedGateway{status: gateway.StatusPending, code: "157"}
	before, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
	require.NoError(t, err)

	result, err := svc.GetTransactionStatus(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, PaymentStatusPending, result.Status)
	require.Contains(t, result.Message, "still being processed")
	after, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestStaleReviewFlag(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	svc := newPaymentTestService(t, pool)
	load := func(ref string) paymentdb.GikiWalletGatewayTransaction {
		row, err := svc.q.GetTransactionByTxnRefNo(ctx, ref)
		require.NoError(t, err)
		return row
	}

	_, recent := seedPayment(t, pool, "PENDING", 23*time.Hour)
	_, failed := seedPayment(t, pool, "FAILED", 30*time.Hour)
	_, declined := seedPayment(t, pool, "UNKNOWN", 30*time.Hour)
	paidUser, paid := seedPayment(t, pool, "PENDING", 30*time.Hour)
	oldUser, old := seedPayment(t, pool, "PENDING", 30*time.Hour)

	// A payment that is confirmed but not credited must keep the code that protects it.
	svc.creditWalletHook = failCreditInSQL
	_, err := svc.finalizeGatewayStatus(ctx, paid, gateway.StatusSuccess, "ok", "000", "rrn", nil)
	require.ErrorIs(t, err, errCreditPending)
	svc.creditWalletHook = nil

	before := load(old)
	for range 2 {
		refs := svc.StalePendingRefNos(ctx)
		require.Subset(t, refs, []string{old, declined, paid, recent})
	}
	flagged := load(old)
	require.Equal(t, staleReviewCode, flagged.GatewayStatusCode.String)
	require.Equal(t, before.Status, flagged.Status)
	require.Equal(t, before.UpdatedAt, flagged.UpdatedAt, "flagging must not extend a polling lock")
	require.Equal(t, staleReviewCode, load(declined).GatewayStatusCode.String)
	require.NotEqual(t, staleReviewCode, load(recent).GatewayStatusCode.String)
	require.NotEqual(t, staleReviewCode, load(failed).GatewayStatusCode.String)
	require.True(t, isPaidCreditPending(load(paid)))

	// Still pending: the flag stays. A definitive result replaces it.
	_, err = svc.finalizeGatewayStatus(ctx, old, gateway.StatusPending, "pending", "157", "", nil)
	require.NoError(t, err)
	require.Equal(t, staleReviewCode, load(old).GatewayStatusCode.String)
	require.Equal(t, flagged.GatewayMessage, load(old).GatewayMessage)

	svc.gatewayClient = scriptedGateway{status: gateway.StatusFailed, code: "004"}
	require.NoError(t, svc.ReconcileTransaction(ctx, declined, 1))
	require.Equal(t, "FAILED", gatewayTxnStatus(t, ctx, pool, declined))
	require.Equal(t, "004", load(declined).GatewayStatusCode.String)

	// The paid payment is credited even though the gateway now answers with a failure.
	require.NoError(t, svc.ReconcileTransaction(ctx, paid, 1))
	requireCreditedOnce(t, pool, svc, paidUser, paid)

	svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}
	require.NoError(t, svc.ReconcileTransaction(ctx, old, 1))
	require.Equal(t, "000", load(old).GatewayStatusCode.String)
	requireCreditedOnce(t, pool, svc, oldUser, old)
}
