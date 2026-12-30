package monitoring

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
)

func sendFrontendEvent(handler http.Handler, body string) int {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/frontend/status", strings.NewReader(body)))
	return response.Code
}

// frontendSeries returns the value of every series, as Prometheus reads it.
func frontendSeries() map[string]string {
	registry := prometheus.NewRegistry()
	registry.MustRegister(frontendEvents)
	response := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := map[string]string{}
	for _, line := range strings.Split(response.Body.String(), "\n") {
		if name, value, ok := strings.Cut(line, "} "); ok {
			series[name+"}"] = value
		}
	}
	return series
}

func TestFrontendStatusComparesVersions(t *testing.T) {
	mine, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	previous := Revision
	t.Cleanup(func() { Revision = previous })
	handler := FrontendStatus()

	for _, test := range []struct{ backend, page, version string }{
		{mine, mine, "same"}, {mine, other, "different"}, {mine, "", "unknown"}, {"unknown", mine, "unknown"},
	} {
		Revision = test.backend
		name := `giki_frontend_events_total{kind="started",version="` + test.version + `"}`
		before, err := strconv.Atoi(frontendSeries()[name])
		require.NoError(t, err, "the series must exist before the first event")
		require.Equal(t, http.StatusNoContent, sendFrontendEvent(handler, `{"kind":"started","revision":"`+test.page+`"}`))
		require.Equal(t, strconv.Itoa(before+1), frontendSeries()[name], test)
	}
}

func TestFrontendStatusRejectsAndNeverRepeatsOtherInput(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	handler := FrontendStatus()
	before := frontendSeries()
	require.Len(t, before, 15)

	for name, body := range map[string]string{
		"empty":         ``,
		"not JSON":      `secret-value`,
		"unknown kind":  `{"kind":"secret-value"}`,
		"no kind":       `{}`,
		"extra field":   `{"kind":"crash","message":"secret-value"}`,
		"bad revision":  `{"kind":"crash","revision":"secret-value"}`,
		"wrong type":    `{"kind":["crash"]}`,
		"second value":  `{"kind":"crash"}{"kind":"crash"}`,
		"trailing text": `{"kind":"crash"} secret-value`,
		"too large":     `{"kind":"crash"` + strings.Repeat(" ", 300) + `}`,
		"long unknown":  `{"kind":"` + strings.Repeat("x", 300) + `"}`,
	} {
		require.Equal(t, http.StatusBadRequest, sendFrontendEvent(handler, body), name)
	}
	require.Equal(t, before, frontendSeries(), "rejected input must not be counted or create series")
	require.NotContains(t, logged.String(), "secret-value")
}

func TestFrontendStatusLimitsAllSendersTogether(t *testing.T) {
	handler := FrontendStatus()
	codes := map[int]int{}
	for i := range 700 {
		request := httptest.NewRequest(http.MethodPost, "/frontend/status", strings.NewReader(`{"kind":"started"}`))
		request.Header.Set("X-Forwarded-For", "203.0.113."+string(rune('0'+i%10)))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		codes[response.Code]++
	}
	require.GreaterOrEqual(t, codes[http.StatusNoContent], 500)
	require.Positive(t, codes[http.StatusTooManyRequests])
}
