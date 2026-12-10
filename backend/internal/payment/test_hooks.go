package payment

// TestHookBeforeCreditWalletLock runs inside creditWalletFromPayment after wallet IDs are resolved, before row locks.
// Not safe with t.Parallel(); reset via ClearTestHooks in t.Cleanup.
var TestHookBeforeCreditWalletLock func()

// ClearTestHooks resets payment test hooks (integration tests only).
func ClearTestHooks() {
	TestHookBeforeCreditWalletLock = nil
}