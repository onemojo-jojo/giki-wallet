package turnstile

import (
	"context"
	std_errors "errors"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

// Check verifies a token for the expected action. A nil verifier fails closed.
func Check(ctx context.Context, verifier Verifier, token, remoteIP, expectedAction string) error {
	if verifier == nil {
		return commonerrors.ErrInternal
	}
	return verifier.Verify(ctx, token, remoteIP, expectedAction)
}

// FailureCode returns a stable CAPTCHA_* code for audit logs.
func FailureCode(err error) string {
	var appErr *commonerrors.AppError
	if std_errors.As(err, &appErr) && appErr.Code != "" {
		return appErr.Code
	}
	return "CAPTCHA_FAILED"
}
