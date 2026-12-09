package dbpool

import (
	"context"
	"errors"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

// DefaultAcquireTimeout is the maximum time to wait for a pool connection.
const DefaultAcquireTimeout = 5 * time.Second

// ContextForAcquire returns a child context bounded by maxAcquire and the parent
// deadline. It never extends a shorter parent deadline.
func ContextForAcquire(parent context.Context, maxAcquire time.Duration) (context.Context, context.CancelFunc) {
	if maxAcquire <= 0 {
		maxAcquire = DefaultAcquireTimeout
	}
	if deadline, ok := parent.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.WithCancel(parent)
		}
		if remaining < maxAcquire {
			return context.WithTimeout(parent, remaining)
		}
	}
	return context.WithTimeout(parent, maxAcquire)
}

// ClassifyAcquireError maps pool acquisition failures to application errors.
// Parent request deadline expiration → 504 REQUEST_TIMEOUT.
// Acquisition cap while parent is still valid → 503 DB_POOL_TIMEOUT.
// context.Canceled on the parent is propagated without remapping to 504.
func ClassifyAcquireError(parent context.Context, err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(parent.Err(), context.Canceled) {
		return err
	}
	if errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	if parentRequestDeadlineExpired(parent) {
		return commonerrors.Wrap(ErrRequestTimeout, err)
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return commonerrors.Wrap(ErrDBPoolTimeout, err)
	}

	return err
}

// parentRequestDeadlineExpired reports whether the parent request deadline has passed.
// It checks the deadline timestamp as well as parent.Err() so request-timeout classification
// does not lose to an acquisition-context race where err is already DeadlineExceeded.
func parentRequestDeadlineExpired(parent context.Context) bool {
	if errors.Is(parent.Err(), context.DeadlineExceeded) {
		return true
	}
	deadline, ok := parent.Deadline()
	if !ok {
		return false
	}
	return !time.Now().Before(deadline)
}
