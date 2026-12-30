package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestPanicsAndFirstErrorsAreCountedOnRealRoutes(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://u:x@127.0.0.1:1/db")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	srv := NewServer(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	metrics := monitoring.New(pool)
	srv.Router.Use(metrics.Middleware)
	srv.MountRoutes()
	srv.Router.Get("/partial", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic("after the response started")
	})
	require.NoError(t, metrics.InitRoutes(srv.Router))
	scrape := func() string {
		rec := httptest.NewRecorder()
		metrics.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return rec.Body.String()
	}
	panics := func(body string) string {
		return regexp.MustCompile(`(?m)^giki_backend_panics_recovered_total (\d+)$`).FindStringSubmatch(body)[1]
	}

	body := scrape()
	require.Equal(t, "0", panics(body))
	for _, route := range []string{"/transport/holds", "/transport/confirm", "/payment/topup", "/booking/payment/response"} {
		require.Contains(t, body, `giki_backend_http_requests_total{method="POST",route="`+route+`",status="500"} 0`)
	}

	// The handlers are nil, so this request panics inside the real middleware stack.
	rec := httptest.NewRecorder()
	srv.Router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/transport/routes", nil))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	body = scrape()
	require.Equal(t, "1", panics(body))
	require.Contains(t, body, `giki_backend_http_requests_total{method="GET",route="/transport/routes",status="500"} 1`)

	srv.Router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/partial", nil))
	body = scrape()
	require.Equal(t, "2", panics(body))
	require.Contains(t, body, `giki_backend_http_requests_total{method="GET",route="/partial",status="200"} 1`)
}
