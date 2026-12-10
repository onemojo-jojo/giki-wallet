package transport

import "github.com/google/uuid"

// Test-only synchronization hooks (nil in production). Not safe with t.Parallel(); tests must
// reset hooks in t.Cleanup and must release any blocking hook via cleanup helpers.

var (
	// TestHookAfterTripAdvisories runs immediately after trip advisory locks (sorted tripIDs).
	// Do not block here while holding advisories if another txn needs the same trip advisory.
	TestHookAfterTripAdvisories func(tripIDs []uuid.UUID)

	// TestHookAfterTripRowForUpdate runs after a trip row FOR UPDATE is acquired in the current transaction.
	TestHookAfterTripRowForUpdate func(tripID uuid.UUID)

	// TestHookAfterCancelTripRowForUpdate is an alias site for CancelTrip; same hook as above if both set, CancelTrip checks this first.
	TestHookAfterCancelTripRowForUpdate func(tripID uuid.UUID)

	TestHookBeforeConfirmBatchWalletLock func()

	TestHookAfterConfirmBatchWalletLock func()

	TestHookBeforeCancelTicketWalletLock func()

	TestHookBeforeCancelTripRefundApply func(ticketID uuid.UUID) error

	// TestHookAfterReleaseAllHoldsTripRowForUpdate runs after ReleaseAllHolds acquires trip FOR UPDATE.
	TestHookAfterReleaseAllHoldsTripRowForUpdate func(tripID uuid.UUID)

	// TestHookAfterCleanupSingleHoldTripRowForUpdate runs after cleanupSingleHold acquires trip FOR UPDATE.
	TestHookAfterCleanupSingleHoldTripRowForUpdate func(tripID uuid.UUID)

	TestHookCleanupSingleHoldAfterTripLock func(holdID, tripID uuid.UUID)

	// TestHookBeforeCancelTripWalletPhase runs after cancel set is fixed and wallets resolved, before wallet row locks.
	TestHookBeforeCancelTripWalletPhase func()
)
