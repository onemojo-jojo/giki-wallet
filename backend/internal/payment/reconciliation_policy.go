package payment

import (
	"errors"

	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	payment "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/jackc/pgx/v5/pgtype"
)

// errTerminalStatusProtected is returned when a guarded status update refuses to overwrite a terminal row.
var errTerminalStatusProtected = errors.New("terminal gateway status protected")

const staleReviewGatewayCode = "STALE_REVIEW"

// authoritativeGatewayFailure is true only when inquiry mapping produced FAILED from a known failure code.
func authoritativeGatewayFailure(inquiry *gateway.InquiryResponse) bool {
	if inquiry == nil || inquiry.Status != gateway.StatusFailed {
		return false
	}
	code := inquiryStatusCode(inquiry)
	return gateway.IsDefinitiveFailureResponseCode(code)
}

// gatewayStatusCodeForUpdate keeps STALE_REVIEW visible across non-terminal gateway responses.
func gatewayStatusCodeForUpdate(existing payment.GikiWalletGatewayTransaction, target PaymentStatus, inquiryCode string) pgtype.Text {
	if target == PaymentStatusSuccess || target == PaymentStatusFailed {
		return pgtype.Text{String: inquiryCode, Valid: inquiryCode != ""}
	}
	if existing.GatewayStatusCode.Valid && existing.GatewayStatusCode.String == staleReviewGatewayCode {
		return existing.GatewayStatusCode
	}
	return pgtype.Text{String: inquiryCode, Valid: inquiryCode != ""}
}