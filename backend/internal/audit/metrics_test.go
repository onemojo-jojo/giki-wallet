package audit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
)

func metricsText(t *testing.T) string {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(Collectors()...)
	rec := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body, err := io.ReadAll(rec.Body)
	require.NoError(t, err)
	return string(body)
}

func resetMetrics() {
	securityEvents.Reset()
	writeFailures.Reset()
}

func TestLostEventsAreCounted(t *testing.T) {
	require.Contains(t, metricsText(t), `giki_security_event_write_failures_total{reason="error"} 0`, "starts at zero")
	resetMetrics()
	pool, err := pgxpool.New(context.Background(), "postgres://user@127.0.0.1:1/none")
	require.NoError(t, err)
	pool.Close()
	svc := NewService(pool)

	event := Event{Action: ActionLoginFailure, Status: StatusFailure, Details: map[string]interface{}{"email": "a@b.pk"}, IPAddress: "192.0.2.7"}
	require.Error(t, svc.LogSecurityEvent(context.Background(), event))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	require.Error(t, svc.LogSecurityEvent(canceled, event))
	require.Error(t, svc.LogSecurityEvent(context.Background(), Event{Action: "from a@b.pk", Status: "odd"}))

	text := metricsText(t)
	require.Contains(t, text, `giki_security_events_total{action="LOGIN_FAILURE",status="FAILURE"} 2`)
	require.Contains(t, text, `giki_security_events_total{action="OTHER",status="FAILURE"} 1`)
	require.Contains(t, text, `giki_security_event_write_failures_total{reason="error"} 2`)
	require.Contains(t, text, `giki_security_event_write_failures_total{reason="canceled"} 1`)
	require.False(t, strings.Contains(text, "a@b.pk") || strings.Contains(text, "192.0.2.7"), "personal data in metrics")
}

func TestSavedEventsPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	resetMetrics()
	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, NewService(pool).LogSecurityEvent(context.Background(),
		Event{Action: ActionRegister, Status: StatusSuccess, IPAddress: "192.0.2.7"}))
	text := metricsText(t)
	require.Contains(t, text, `giki_security_events_total{action="REGISTER",status="SUCCESS"} 1`)
	require.NotContains(t, text, `giki_security_event_write_failures_total{reason=`)
}
