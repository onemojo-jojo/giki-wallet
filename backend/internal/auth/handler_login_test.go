package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/turnstile"
	"github.com/stretchr/testify/require"
)

type mockTurnstileVerifier struct {
	err error
}

func (m mockTurnstileVerifier) Verify(context.Context, string, string, string) error {
	return m.err
}

type spyLoginService struct {
	called bool
}

func (s *spyLoginService) Login(context.Context, LoginParams) (*LoginResult, error) {
	s.called = true
	return nil, ErrInvalidPassword
}

func TestLoginRejectsMissingTurnstileToken(t *testing.T) {
	svc := &spyLoginService{}
	h := NewHandler(&Service{}, nil, "/auth/refresh", mockTurnstileVerifier{err: turnstile.ErrCaptchaRequired})
	h.loginSvc = svc

	body, _ := json.Marshal(LoginParams{Email: "u@giki.edu.pk", Password: "secret"})
	req := httptest.NewRequest(http.MethodPost, "/auth/signin", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.Login(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.False(t, svc.called)
}

func TestLoginDoesNotCallServiceWhenCaptchaFails(t *testing.T) {
	svc := &spyLoginService{}
	h := NewHandler(&Service{}, nil, "/auth/refresh", mockTurnstileVerifier{err: turnstile.ErrCaptchaFailed})
	h.loginSvc = svc

	body, _ := json.Marshal(LoginParams{
		Email:          "u@giki.edu.pk",
		Password:       "secret",
		TurnstileToken: "bad-token",
	})
	req := httptest.NewRequest(http.MethodPost, "/auth/signin", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.Login(rec, req)

	require.Equal(t, http.StatusForbidden, rec.Code)
	require.False(t, svc.called)
}

func TestLoginCallsServiceAfterSuccessfulCaptcha(t *testing.T) {
	svc := &spyLoginService{}
	h := NewHandler(&Service{}, nil, "/auth/refresh", mockTurnstileVerifier{err: nil})
	h.loginSvc = svc

	body, _ := json.Marshal(LoginParams{
		Email:          "u@giki.edu.pk",
		Password:       "secret",
		TurnstileToken: "good-token",
	})
	req := httptest.NewRequest(http.MethodPost, "/auth/signin", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.Login(rec, req)

	require.True(t, svc.called)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestLoginCaptchaInvalidDoesNotAuthenticate(t *testing.T) {
	svc := &spyLoginService{}
	h := NewHandler(&Service{}, nil, "/auth/refresh", mockTurnstileVerifier{err: turnstile.ErrCaptchaInvalid})
	h.loginSvc = svc

	body, _ := json.Marshal(LoginParams{
		Email:          "u@giki.edu.pk",
		Password:       "secret",
		TurnstileToken: "stale-token",
	})
	req := httptest.NewRequest(http.MethodPost, "/auth/signin", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.Login(rec, req)

	require.False(t, svc.called)
	require.Equal(t, http.StatusForbidden, rec.Code)
}

var _ = audit.ActionLoginCaptcha
