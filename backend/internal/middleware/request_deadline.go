package middleware

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/hash-walker/giki-wallet/internal/common/dbpool"
)

// DeadlineMode controls how the middleware responds when the deadline passes
// without the handler writing a response.
type DeadlineMode int

const (
	DeadlineJSON504 DeadlineMode = iota
	DeadlineRedirectPending
)

type deadlineConfig struct {
	mode DeadlineMode
}

// DeadlineOption configures RequestDeadline behavior.
type DeadlineOption func(*deadlineConfig)

// WithRedirectPending uses the card-callback pending redirect on deadline.
func WithRedirectPending() DeadlineOption {
	return func(cfg *deadlineConfig) {
		cfg.mode = DeadlineRedirectPending
	}
}

// RequestDeadline attaches a cooperative context deadline to the request.
// Handlers must honor ctx cancellation; WriteTimeout is the connection backstop.
func RequestDeadline(timeout time.Duration, opts ...DeadlineOption) func(http.Handler) http.Handler {
	cfg := deadlineConfig{mode: DeadlineJSON504}
	for _, opt := range opts {
		opt(&cfg)
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()

			tracker := &responseTracker{ResponseWriter: w}
			next.ServeHTTP(tracker, r.WithContext(ctx))

			if tracker.wrote || ctx.Err() == nil {
				return
			}
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return
			}

			requestID := GetRequestID(r.Context())
			switch cfg.mode {
			case DeadlineRedirectPending:
				appURL, _ := r.Context().Value(paymentAppURLKey).(string)
				if appURL == "" {
					HandleError(w, dbpool.ErrRequestTimeout, requestID)
					return
				}
				http.Redirect(w, r, appURL+"/payment/pending", http.StatusSeeOther)
			default:
				HandleError(w, dbpool.ErrRequestTimeout, requestID)
			}
		})
	}
}

type contextKeyPaymentAppURL string

const paymentAppURLKey contextKeyPaymentAppURL = "payment_app_url"

// WithPaymentAppURL stores the application URL for callback redirect deadlines.
func WithPaymentAppURL(appURL string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), paymentAppURLKey, appURL)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

type responseTracker struct {
	http.ResponseWriter
	wrote bool
}

func (t *responseTracker) WriteHeader(code int) {
	if !t.wrote {
		t.wrote = true
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *responseTracker) Write(b []byte) (int, error) {
	if !t.wrote {
		t.wrote = true
	}
	return t.ResponseWriter.Write(b)
}

func (t *responseTracker) Unwrap() http.ResponseWriter {
	return t.ResponseWriter
}

func (t *responseTracker) Flush() {
	if flusher, ok := t.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}
