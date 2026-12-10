package wallet

import "github.com/google/uuid"

// TestHookOnWalletRowLock is invoked from LockWalletsForUpdate for each wallet ID (sorted order).
// Not safe with t.Parallel(); reset in test Cleanup.
var TestHookOnWalletRowLock func(walletID uuid.UUID)

// TestHookOnWalletLockBatch is invoked once per LockWalletsForUpdate call with the sorted wallet ID batch.
var TestHookOnWalletLockBatch func(walletIDs []uuid.UUID)

// TestWalletRowLockDeniedWhenSet causes LockWalletsForUpdate to fail when true.
// Tests set this after the composed lock phase to ensure Apply does not acquire row locks.
var TestWalletRowLockDeniedWhenSet func() bool