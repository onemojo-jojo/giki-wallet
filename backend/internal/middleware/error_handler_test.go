package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/stretchr/testify/require"
)

func requireErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	var body common.APIResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	errObj, ok := body.Error.(map[string]interface{})
	require.True(t, ok, "unexpected error body: %v", body.Error)
	require.Equal(t, code, errObj["code"])
}

func TestHandleErrorKeepsNestedTimeoutClassification(t *testing.T) {
	for _, timeout := range []*commonerrors.AppError{commonerrors.ErrDBPoolTimeout, commonerrors.ErrRequestTimeout} {
		inner := commonerrors.Wrap(timeout, context.DeadlineExceeded)
		nested := commonerrors.Wrap(commonerrors.ErrDatabase, fmt.Errorf("finalize: %w", commonerrors.Wrap(commonerrors.ErrInternal, inner)))

		rec := httptest.NewRecorder()
		HandleError(rec, nested, "req")
		requireErrorResponse(t, rec, timeout.StatusCode, timeout.Code)
	}
}

// gatewayTimeoutError is what the gateway client returns when its own timeout fires.
func gatewayTimeoutError(t *testing.T) error {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)

	client := &http.Client{Timeout: 50 * time.Millisecond}
	_, err := client.Get(server.URL)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the client's timeout looks like a context deadline")
	return commonerrors.Wrap(commonerrors.ErrGatewayUnavailable, commonerrors.Wrap(commonerrors.ErrExternalService, err))
}

func TestGatewayClientTimeoutStaysGatewayErrorWhileRequestIsLive(t *testing.T) {
	err := gatewayTimeoutError(t)
	rec := httptest.NewRecorder()
	RequestDeadline(time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		HandleError(w, err, "req")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))

	requireErrorResponse(t, rec, http.StatusBadGateway, "GATEWAY_UNAVAILABLE")
}

func TestHandleErrorAfterRequestDeadline(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"wrapped deadline", commonerrors.Wrap(commonerrors.ErrDatabase, context.DeadlineExceeded), 504, "REQUEST_TIMEOUT"},
		{"cause lost by the service", commonerrors.ErrInternal, 504, "REQUEST_TIMEOUT"},
		{"plain error", errors.New("boom"), 504, "REQUEST_TIMEOUT"},
		{"pool timeout reported first", commonerrors.ErrDBPoolTimeout, 503, "DB_POOL_TIMEOUT"},
		{"client errors keep their answer", commonerrors.ErrInvalidInput, 400, "INVALID_INPUT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			RequestDeadline(10*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				HandleError(w, tt.err, "req")
			})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			requireErrorResponse(t, rec, tt.status, tt.code)
		})
	}
}

func TestClientCancellationIsNotATimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	RequestDeadline(time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		HandleError(w, commonerrors.Wrap(commonerrors.ErrDatabase, r.Context().Err()), "req")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))

	requireErrorResponse(t, rec, http.StatusInternalServerError, "DATABASE_ERROR")
}

func TestHandleErrorOrdinaryErrorsAreUnchanged(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleError(rec, commonerrors.Wrap(commonerrors.ErrDatabase, errors.New("relation missing")), "req")
	requireErrorResponse(t, rec, http.StatusInternalServerError, "DATABASE_ERROR")

	rec = httptest.NewRecorder()
	HandleError(rec, errors.New("boom"), "req")
	requireErrorResponse(t, rec, http.StatusInternalServerError, "INTERNAL_ERROR")
}
