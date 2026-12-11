package turnstile

import "context"

// LoginAction is the Turnstile action value expected for sign-in.
const LoginAction = "login"

// Verifier validates a Turnstile response token server-side.
type Verifier interface {
	Verify(ctx context.Context, token string, remoteIP string) error
}
