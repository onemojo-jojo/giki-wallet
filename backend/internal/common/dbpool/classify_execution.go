package dbpool

import (
	"context"
	"errors"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

// ClassifyExecutionError maps query/execution failures to application errors.
// Parent request deadline expiration → 504 REQUEST_TIMEOUT.
// context.Canceled is propagated without remapping to 504.
// Other errors are returned unchanged (not blindly classified as timeouts).
func ClassifyExecutionError(parent context.Context, err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(parent.Err(), context.Canceled) {
		return err
	}
	if errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	if errors.Is(parent.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return commonerrors.Wrap(ErrRequestTimeout, err)
	}

	return err
}