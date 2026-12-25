package monitoring

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

// newMetrics mounts routes the way the API does: groups, sub-routers and "/" roots.
// The pool connects lazily, so no database is needed.
func newMetrics(t *testing.T) (*Metrics, http.Handler) {
	t.Helper()
	m := New(readinessPool(t, "postgres://u:x@127.0.0.1:1/db", 7))
	r := chi.NewRouter()
	r.Use(m.Middleware)
	status := func(w http.ResponseWriter, r *http.Request) {
		code := http.StatusOK
		_, _ = fmt.Sscan(r.Header.Get("X-Status"), &code)
		w.WriteHeader(code)
	}
	r.Get("/health", status)
	r.Post("/callback", status)
	r.Post("/callback/", status)
	r.Route("/transport", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Post("/holds", status)
			r.Delete("/tickets/{id}", status)
		})
	})
	r.Route("/admin", func(r chi.Router) {
		r.Route("/users", func(r chi.Router) {
			r.Get("/", status)
			r.Put("/{id}", status)
		})
	})
	r.Method(http.MethodGet, "/metrics", m)
	require.NoError(t, m.InitRoutes(r))
	return m, r
}

func send(h http.Handler, method, path, status string) {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("X-Status", status)
	h.ServeHTTP(httptest.NewRecorder(), req)
}

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "text/plain; version=0.0.4")
	return rec.Body.String()
}

func requestSeries(body string) []string {
	return regexp.MustCompile(`(?m)^giki_backend_http_requests_total\{.*`).FindAllString(body, -1)
}

func TestServerErrorsStartAtZeroAndCountOnTheSameSeries(t *testing.T) {
	_, h := newMetrics(t)
	before := scrape(t, h)
	requests := []struct{ method, path, route string }{
		{"GET", "/health", "/health"},
		{"POST", "/callback", "/callback"},
		{"POST", "/callback/", "/callback"},
		{"POST", "/transport/holds", "/transport/holds"},
		{"DELETE", "/transport/tickets/42", "/transport/tickets/{id}"},
		{"GET", "/admin/users/", "/admin/users"},
		{"PUT", "/admin/users/42", "/admin/users/{id}"},
	}
	for _, r := range requests {
		for _, status := range []string{"500", "502", "503", "504"} {
			require.Contains(t, before, fmt.Sprintf("giki_backend_http_requests_total{method=%q,route=%q,status=%q} 0\n", r.method, r.route, status))
			send(h, r.method, r.path, status)
		}
	}
	after := scrape(t, h)
	// No request may have created a series that did not already start at zero.
	require.Len(t, requestSeries(after), len(requestSeries(before)))
	require.Contains(t, after, `giki_backend_http_requests_total{method="POST",route="/transport/holds",status="500"} 1`)
	require.Contains(t, after, `giki_backend_http_requests_total{method="POST",route="/callback",status="500"} 2`)
}

func TestClientInputCannotCreateSeries(t *testing.T) {
	_, h := newMetrics(t)
	for i := range 2000 {
		send(h, fmt.Sprintf("SECRET%d", i), "/health", "200")
		send(h, "GET", fmt.Sprintf("/secret/%d?ref=secret%d", i, i), "200")
		send(h, "DELETE", fmt.Sprintf("/transport/tickets/secret%d", i), "200")
	}
	body := scrape(t, h)
	require.NotContains(t, strings.ToLower(body), "secret")
	var used []string
	for _, line := range requestSeries(body) {
		if !strings.HasSuffix(line, " 0") {
			used = append(used, line)
		}
	}
	require.ElementsMatch(t, []string{
		`giki_backend_http_requests_total{method="other",route="unmatched",status="405"} 2000`,
		`giki_backend_http_requests_total{method="GET",route="unmatched",status="404"} 2000`,
		`giki_backend_http_requests_total{method="DELETE",route="/transport/tickets/{id}",status="200"} 2000`,
	}, used)
}

// The names, labels and buckets that existing rules and queries use.
func TestExistingMetricsKeepTheirFormat(t *testing.T) {
	_, h := newMetrics(t)
	send(h, "POST", "/transport/holds", "409")
	body := scrape(t, h)
	labels := `method="POST",route="/transport/holds",status="409"`
	for _, line := range []string{
		"# TYPE giki_backend_http_requests_total counter",
		"giki_backend_http_requests_total{" + labels + "} 1",
		"# TYPE giki_backend_http_request_duration_seconds histogram",
		"giki_backend_http_request_duration_seconds_bucket{" + labels + `,le="10"} 1`,
		"giki_backend_http_request_duration_seconds_bucket{" + labels + `,le="120"} 1`,
		"giki_backend_http_request_duration_seconds_bucket{" + labels + `,le="+Inf"} 1`,
		"giki_backend_http_request_duration_seconds_count{" + labels + "} 1",
		"# TYPE giki_backend_db_pool_connections gauge",
		`giki_backend_db_pool_connections{state="total"} 0`,
		`giki_backend_db_pool_connections{state="acquired"} 0`,
		`giki_backend_db_pool_connections{state="idle"} 0`,
		`giki_backend_db_pool_connections{state="constructing"} 0`,
		"giki_backend_db_pool_max_connections 7",
		"# TYPE giki_backend_db_pool_acquire_total counter",
		"giki_backend_db_pool_acquire_total 0",
		"giki_backend_db_pool_empty_acquire_total 0",
		"giki_backend_db_pool_canceled_acquire_total 0",
		"# TYPE giki_backend_db_pool_acquire_duration_seconds_total counter",
		"giki_backend_db_pool_acquire_duration_seconds_total 0",
		"giki_backend_http_requests_in_flight 0",
	} {
		require.Contains(t, body, line+"\n")
	}
	require.Contains(t, body, "giki_backend_http_request_duration_seconds_sum{"+labels+"} ")
	require.Regexp(t, `giki_backend_build_info\{goversion="go[^"]+",revision="unknown"\} 1`, body)
	require.Contains(t, body, "go_goroutines ")
}

type blockedWriter struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
	once             sync.Once
}

func (w *blockedWriter) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.writing) })
	<-w.release
	return len(b), nil
}

func TestSlowScrapeDoesNotBlockRequests(t *testing.T) {
	_, h := newMetrics(t)
	slow := &blockedWriter{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), release: make(chan struct{})}
	scraped := make(chan struct{})
	go func() {
		defer close(scraped)
		h.ServeHTTP(slow, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	}()
	<-slow.writing
	served := make(chan struct{})
	go func() {
		defer close(served)
		send(h, "GET", "/health", "200")
	}()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Error("a request waited for a slow metrics reader")
	}
	close(slow.release)
	<-scraped
	<-served
}

func TestConcurrentRequestsAndScrapes(t *testing.T) {
	_, h := newMetrics(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 200 {
				send(h, "POST", "/transport/holds", "500")
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/metrics", nil))
			}
		}()
	}
	wg.Wait()
	body := scrape(t, h)
	require.Contains(t, body, `giki_backend_http_requests_total{method="POST",route="/transport/holds",status="500"} 4000`)
	require.Contains(t, body, "giki_backend_http_requests_in_flight 0\n")
}

func TestInFlightCountsOpenRequests(t *testing.T) {
	m, h := newMetrics(t)
	inside := m.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, scrape(t, h))
	}))
	r := chi.NewRouter()
	r.Method(http.MethodGet, "/open", inside)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open", nil))
	require.Contains(t, rec.Body.String(), "giki_backend_http_requests_in_flight 1\n")
}
