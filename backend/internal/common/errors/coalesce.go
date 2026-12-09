package errors

import (
	"context"
	std_errors "errors"
	"net/http"
)

const (
	codeRequestTimeout = "REQUEST_TIMEOUT"
	codeDBPoolTimeout    = "DB_POOL_TIMEOUT"
)

// ResolveForResponse picks the AppError that should be returned to HTTP clients.
// Timeout-classified errors anywhere in the chain take precedence over outer wrappers
// such as ErrDatabase. Parent cancellation is not mapped to 504.
func ResolveForResponse(err error) (*AppError, bool) {
	if err == nil {
		return nil, false
	}

	var fallback *AppError
	for chain := err; chain != nil; {
		var app *AppError
		if std_errors.As(chain, &app) {
			switch app.Code {
			case codeRequestTimeout, codeDBPoolTimeout:
				return app, true
			}
			if fallback == nil {
				fallback = app
			}
		}
		chain = std_errors.Unwrap(chain)
	}

	if std_errors.Is(err, context.Canceled) && !std_errors.Is(err, context.DeadlineExceeded) {
		return nil, false
	}

	if std_errors.Is(err, context.DeadlineExceeded) {
		return New(codeRequestTimeout, http.StatusGatewayTimeout, "Request deadline exceeded"), true
	}

	if fallback != nil {
		return fallback, true
	}

	return nil, false
}