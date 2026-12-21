package turnstile

import "context"

const (
	LoginAction          = "login"
	SignupAction         = "signup"
	ForgotPasswordAction = "forgot_password"
	ResetPasswordAction  = "reset_password"
	TopUpAction          = "topup"
	HoldAction           = "hold"
	ConfirmBookingAction = "confirm_booking"
)

// Verifier validates a Turnstile response token server-side.
type Verifier interface {
	Verify(ctx context.Context, token string, remoteIP string, expectedAction string) error
}
