package dbpool

import (
	"net/http"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

var (
	// ErrRequestTimeout is returned when the route request deadline expires.
	ErrRequestTimeout = commonerrors.New("REQUEST_TIMEOUT", http.StatusGatewayTimeout, "Request deadline exceeded")

	// ErrDBPoolTimeout is returned when a connection cannot be acquired within the cap.
	ErrDBPoolTimeout = commonerrors.New("DB_POOL_TIMEOUT", http.StatusServiceUnavailable, "Database is busy, please retry")
)
