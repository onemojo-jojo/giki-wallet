package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/turnstile"
	"github.com/stretchr/testify/require"
)

type mockTurnstileVerifier struct {
	err error
}

func (m mockTurnstileVerifier) Verify(context.Context, string, string, string) error {
	return m.err
}

type spyConfirmService struct {
	called bool
}

func (s *spyConfirmService) ConfirmBatch(context.Context, uuid.UUID, string, []ConfirmItem) (*ConfirmBatchResponse, error) {
	s.called = true
	return &ConfirmBatchResponse{Tickets: []BookTicketResponse{}}, nil
}

func confirmRequest(t *testing.T, body ConfirmBatchRequest) *http.Request {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/transport/confirm", bytes.NewReader(payload))
	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	return req.WithContext(auth.WithUser(req.Context(), userID, "STUDENT"))
}

func TestConfirmBatchRejectsMissingTurnstileToken(t *testing.T) {
	svc := &spyConfirmService{}
	h := NewHandler(nil, nil, mockTurnstileVerifier{err: turnstile.ErrCaptchaRequired})
	h.confirmSvc = svc

	rec := httptest.NewRecorder()
	h.ConfirmBatch(rec, confirmRequest(t, ConfirmBatchRequest{}))

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.False(t, svc.called)
}

func TestConfirmBatchDoesNotCallServiceWhenCaptchaFails(t *testing.T) {
	svc := &spyConfirmService{}
	h := NewHandler(nil, nil, mockTurnstileVerifier{err: turnstile.ErrCaptchaFailed})
	h.confirmSvc = svc

	rec := httptest.NewRecorder()
	h.ConfirmBatch(rec, confirmRequest(t, ConfirmBatchRequest{TurnstileToken: "bad-token"}))

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.False(t, svc.called)
}

func TestConfirmBatchCallsServiceAfterSuccessfulCaptcha(t *testing.T) {
	svc := &spyConfirmService{}
	h := NewHandler(nil, nil, mockTurnstileVerifier{err: nil})
	h.confirmSvc = svc

	rec := httptest.NewRecorder()
	h.ConfirmBatch(rec, confirmRequest(t, ConfirmBatchRequest{TurnstileToken: "good-token"}))

	require.True(t, svc.called)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestConfirmBatchCaptchaInvalidDoesNotConfirm(t *testing.T) {
	svc := &spyConfirmService{}
	h := NewHandler(nil, nil, mockTurnstileVerifier{err: turnstile.ErrCaptchaInvalid})
	h.confirmSvc = svc

	rec := httptest.NewRecorder()
	h.ConfirmBatch(rec, confirmRequest(t, ConfirmBatchRequest{TurnstileToken: "stale-token"}))

	require.False(t, svc.called)
	require.Equal(t, http.StatusForbidden, rec.Code)
}
