package payment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// vanishingGateway deletes the transaction during the inquiry, so completing the payment fails.
type vanishingGateway struct {
	cardGateway
	pool *pgxpool.Pool
}

func (g vanishingGateway) Inquiry(ctx context.Context, req gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	if _, err := g.pool.Exec(ctx, `DELETE FROM giki_wallet.gateway_transactions WHERE txn_ref_no = $1`, g.ref); err != nil {
		return nil, err
	}
	return g.cardGateway.Inquiry(ctx, req)
}

// The pool has one connection, so writing the audit record while the payment
// transaction is open would wait for a second one until the request times out.
func TestCardCallbackUsesOnePoolConnection(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        gateway.Status
		code          string
		creditFails   bool
		txnVanishes   bool
		wantPage      string
		wantProcessed bool
	}{
		{name: "paid", status: gateway.StatusSuccess, code: "000", wantPage: "/payment/success?txn=", wantProcessed: true},
		{name: "declined", status: gateway.StatusFailed, code: "004", wantPage: "/payment/failed?txn="},
		{name: "paid but credit fails", status: gateway.StatusSuccess, code: "000", creditFails: true, wantPage: "/payment/pending?txn="},
		{name: "processing error", status: gateway.StatusSuccess, code: "000", txnVanishes: true, wantPage: "/payment/pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setup := openPaymentTestPool(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			userID, ref := seedPayment(t, setup, "PENDING", 0)
			_, err := setup.Exec(ctx, `UPDATE giki_wallet.gateway_transactions SET payment_method = 'CARD' WHERE txn_ref_no = $1`, ref)
			require.NoError(t, err)

			config := setup.Config()
			config.MaxConns = 1
			single, err := pgxpool.NewWithConfig(ctx, config)
			require.NoError(t, err)
			t.Cleanup(single.Close)

			svc := newPaymentTestService(t, single)
			card := cardGateway{scriptedGateway{status: tc.status, code: tc.code}, ref}
			svc.gatewayClient = card
			if tc.txnVanishes {
				svc.gatewayClient = vanishingGateway{card, setup}
			}
			if tc.creditFails {
				svc.creditWalletHook = failCreditInSQL
			}

			req := httptest.NewRequest(http.MethodPost, "/booking/payment/response", strings.NewReader("pp_TxnRefNo="+ref)).WithContext(ctx)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			NewHandler(svc, nil).CardCallBack(rec, req)

			require.NoError(t, ctx.Err(), "the callback waited for a second connection")
			wantPage := tc.wantPage
			if strings.HasSuffix(wantPage, "=") {
				wantPage += ref
			}
			require.Equal(t, wantPage, rec.Header().Get("Location"))

			var processed bool
			var processError pgtype.Text
			require.NoError(t, setup.QueryRow(ctx, `SELECT processed, process_error FROM giki_wallet.payment_audit_log WHERE txn_ref_no = $1`, ref).
				Scan(&processed, &processError))
			require.Equal(t, tc.wantProcessed, processed)
			require.Equal(t, !tc.wantProcessed, processError.Valid, "every other outcome should record its reason")
			if tc.wantProcessed {
				requireCreditedOnce(t, setup, svc, userID, ref)
			}
		})
	}
}
