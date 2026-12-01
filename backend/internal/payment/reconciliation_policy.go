package payment

import (
	"errors"

	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
)

// errTerminalStatusProtected is returned when a guarded status update refuses to overwrite a terminal row.
var errTerminalStatusProtected = errors.New("terminal gateway status protected")

// authoritativeGatewayFailure is true only when inquiry mapping produced FAILED from a known failure code.
func authoritativeGatewayFailure(inquiry *gateway.InquiryResponse) bool {
	if inquiry == nil || inquiry.Status != gateway.StatusFailed {
		return false
	}
	code := inquiryStatusCode(inquiry)
	return gateway.IsDefinitiveFailureResponseCode(code)
}