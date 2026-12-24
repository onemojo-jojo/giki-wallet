package middleware

import (
	"context"
	"errors"
	"net/http"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

// RequestDeadline attaches a cooperative context deadline to the request.
// Handlers must honor ctx cancellation; the server's WriteTimeout is the backstop.
// Deadlines only ever shorten, so do not nest a longer one inside a shorter one.
func RequestDeadline(timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()

			dw := &deadlineWriter{ResponseWriter: w, ctx: ctx}
			next.ServeHTTP(dw, r.WithContext(ctx))

			if !dw.wrote && dw.expired() {
				HandleError(dw, commonerrors.ErrRequestTimeout, GetRequestID(r.Context()))
			}
		})
	}
}

// deadlineWriter lets HandleError tell the request's own deadline apart from other
// timeouts that also match context.DeadlineExceeded, such as http.Client.Timeout.
type deadlineWriter struct {
	http.ResponseWriter
	ctx   context.Context
	wrote bool
}

func (w *deadlineWriter) expired() bool {
	return errors.Is(w.ctx.Err(), context.DeadlineExceeded)
}

func (w *deadlineWriter) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *deadlineWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *deadlineWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		w.wrote = true
		flusher.Flush()
	}
}

// requestDeadlineExpired reports whether w belongs to a request whose deadline passed.
func requestDeadlineExpired(w http.ResponseWriter) bool {
	for w != nil {
		if dw, ok := w.(*deadlineWriter); ok {
			return dw.expired()
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = unwrapper.Unwrap()
	}
	return false
}
