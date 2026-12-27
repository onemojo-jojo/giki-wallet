package payment

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/stretchr/testify/require"
)

func TestStatusByKeyOnlyReadsTheCallersPayment(t *testing.T) {
	f := newOutageFixture(t)
	request := topUpRequest(PaymentMethodMWallet)
	router := chi.NewRouter()
	h := NewHandler(f.service, f.service.walletS)
	router.Get("/payment/status/{txnRefNo}", h.CheckStatus)
	router.Get("/payment/status/key/{idempotencyKey}", h.CheckStatusByKey)
	get := func(userID uuid.UUID, key string) (int, TopUpResult) {
		r := httptest.NewRequest(http.MethodGet, "/payment/status/key/"+key, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), userID, "STUDENT")))
		var body struct{ Data TopUpResult }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return w.Code, body.Data
	}

	// A top-up that never arrived is reported as missing, not created or charged.
	code, _ := get(f.userID, request.IdempotencyKey.String())
	require.Equal(t, http.StatusNotFound, code)
	require.Zero(t, f.records(t))
	require.Zero(t, f.gateway.calls)

	created, err := f.service.InitiatePayment(f.ctx, request)
	require.NoError(t, err)
	calls := f.gateway.calls

	code, _ = get(uuid.New(), request.IdempotencyKey.String())
	require.Equal(t, http.StatusNotFound, code)
	code, _ = get(f.userID, "not-a-key")
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, calls, f.gateway.calls)

	code, found := get(f.userID, request.IdempotencyKey.String())
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, created.TxnRefNo, found.TxnRefNo)
	require.Equal(t, PaymentStatusPending, found.Status)

	f.gateway.status = gateway.StatusSuccess
	for range 2 {
		code, found = get(f.userID, request.IdempotencyKey.String())
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, PaymentStatusSuccess, found.Status)
	}
	f.requireCreditedOnce(t)
	require.Equal(t, 1, f.records(t))
	require.Equal(t, calls+3, f.gateway.calls) // three inquiries, no new submission
}
