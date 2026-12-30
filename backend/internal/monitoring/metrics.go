package monitoring

import (
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Revision is the Git commit of the build. backend/Dockerfile sets it.
var Revision = "unknown"

// PanicsRecovered counts panics that middleware.ErrorHandler caught. A panic after
// the response has started is not a 5xx, so request counts alone can miss it.
var PanicsRecovered = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "giki_backend_panics_recovered_total",
	Help: "Panics recovered while handling HTTP requests.",
})

// Top-ups wait for the gateway, so the buckets go well past 10 seconds.
var durationBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}

// Metrics exposes HTTP, connection pool, runtime and build metrics to Prometheus.
// Label values come only from fixed sets: never from paths, queries or raw methods.
type Metrics struct {
	http.Handler
	registry *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight prometheus.Gauge
}

func New(pool *pgxpool.Pool) *Metrics {
	labels := []string{"method", "route", "status"}
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "giki_backend_http_requests_total",
			Help: "HTTP requests handled.",
		}, labels),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "giki_backend_http_request_duration_seconds",
			Help:    "HTTP request duration in seconds.",
			Buckets: durationBuckets,
		}, labels),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "giki_backend_http_requests_in_flight",
			Help: "HTTP requests being handled now.",
		}),
	}
	build := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "giki_backend_build_info",
		Help:        "Always 1. The labels identify the running build.",
		ConstLabels: prometheus.Labels{"revision": Revision, "goversion": runtime.Version()},
	})
	build.Set(1)

	registry := prometheus.NewRegistry()
	registry.MustRegister(m.requests, m.duration, m.inFlight, PanicsRecovered, frontendEvents, build, poolCollector{pool},
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m.registry = registry
	// One failing collector must not hide the rest: BackendDown fires on a failed scrape.
	m.Handler = promhttp.HandlerFor(registry, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})
	return m
}

// Register adds metrics that other packages own.
func (m *Metrics) Register(collectors ...prometheus.Collector) {
	m.registry.MustRegister(collectors...)
}

// InitRoutes starts the server error counters of every route at zero. Prometheus
// ignores the first value of a new series, so without this a route's first errors
// would not count as an increase. Call it after the routes are mounted.
func (m *Metrics) InitRoutes(routes chi.Routes) error {
	return chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// chi drops the trailing slash from the pattern it reports for a request.
		if route != "/" {
			route = strings.TrimSuffix(route, "/")
		}
		for _, status := range []string{"500", "502", "503", "504"} {
			m.requests.WithLabelValues(methodLabel(method), route, status)
		}
		return nil
	})
}

func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			next.ServeHTTP(w, r)
			return
		}
		m.inFlight.Inc()
		defer m.inFlight.Dec()
		wrapped := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(wrapped, r)
		route := chi.RouteContext(r.Context()).RoutePattern()
		if route == "" {
			route = "unmatched"
		}
		method, status := methodLabel(r.Method), strconv.Itoa(wrapped.status)
		m.requests.WithLabelValues(method, route, status).Inc()
		m.duration.WithLabelValues(method, route, status).Observe(time.Since(start).Seconds())
	})
}

// methodLabel keeps invented HTTP methods from creating new series.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	}
	return "other"
}

type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
		w.ResponseWriter.WriteHeader(code)
	}
}
func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *statusWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

var (
	poolConnections     = prometheus.NewDesc("giki_backend_db_pool_connections", "Database pool connections by state.", []string{"state"}, nil)
	poolMaxConnections  = prometheus.NewDesc("giki_backend_db_pool_max_connections", "Configured maximum database pool connections.", nil, nil)
	poolAcquires        = prometheus.NewDesc("giki_backend_db_pool_acquire_total", "Total database pool acquisitions.", nil, nil)
	poolEmptyAcquires   = prometheus.NewDesc("giki_backend_db_pool_empty_acquire_total", "Acquisitions that found the pool empty and waited.", nil, nil)
	poolCanceled        = prometheus.NewDesc("giki_backend_db_pool_canceled_acquire_total", "Canceled database pool acquisitions.", nil, nil)
	poolAcquireDuration = prometheus.NewDesc("giki_backend_db_pool_acquire_duration_seconds_total", "Total time spent acquiring connections.", nil, nil)
)

// poolCollector reads the pool once per scrape, so its values agree with each other.
type poolCollector struct{ pool *pgxpool.Pool }

func (c poolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{poolConnections, poolMaxConnections, poolAcquires, poolEmptyAcquires, poolCanceled, poolAcquireDuration} {
		ch <- desc
	}
}

func (c poolCollector) Collect(ch chan<- prometheus.Metric) {
	stat := c.pool.Stat()
	gauge := func(desc *prometheus.Desc, value int32, labels ...string) {
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(value), labels...)
	}
	counter := func(desc *prometheus.Desc, value float64) {
		ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, value)
	}
	gauge(poolConnections, stat.TotalConns(), "total")
	gauge(poolConnections, stat.AcquiredConns(), "acquired")
	gauge(poolConnections, stat.IdleConns(), "idle")
	gauge(poolConnections, stat.ConstructingConns(), "constructing")
	gauge(poolMaxConnections, stat.MaxConns())
	counter(poolAcquires, float64(stat.AcquireCount()))
	counter(poolEmptyAcquires, float64(stat.EmptyAcquireCount()))
	counter(poolCanceled, float64(stat.CanceledAcquireCount()))
	counter(poolAcquireDuration, stat.AcquireDuration().Seconds())
}
