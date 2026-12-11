package turnstile

import (
	"net/http"

	"github.com/hash-walker/giki-wallet/internal/common/errors"
)

var (
	ErrCaptchaRequired = errors.New("CAPTCHA_REQUIRED", http.StatusBadRequest, "Security verification is required. Please complete the challenge and try again.")
	ErrCaptchaFailed   = errors.New("CAPTCHA_FAILED", http.StatusForbidden, "Security verification failed. Please try again.")
	ErrCaptchaInvalid  = errors.New("CAPTCHA_INVALID", http.StatusForbidden, "Security verification is invalid or expired. Please try again.")
)
