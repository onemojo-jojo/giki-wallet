package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRequestDeadlineAnswersWhenHandlerDoesNot(t *testing.T) {
	rec := httptest.NewRecorder()
	RequestDeadline(10*time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	requireErrorResponse(t, rec, http.StatusGatewayTimeout, "REQUEST_TIMEOUT")
}

func TestRequestDeadlineKeepsHandlerResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	RequestDeadline(10*time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		http.Redirect(w, r, "/payment/pending", http.StatusSeeOther)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))

	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/payment/pending", rec.Header().Get("Location"))
}

func TestRequestDeadlineIgnoresClientCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	RequestDeadline(time.Minute)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))

	require.Empty(t, rec.Body.String())
}
