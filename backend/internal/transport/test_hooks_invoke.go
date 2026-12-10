package transport

import "github.com/google/uuid"

func invokeAfterTripRowForUpdate(tripID uuid.UUID) {
	if TestHookAfterCancelTripRowForUpdate != nil {
		TestHookAfterCancelTripRowForUpdate(tripID)
		return
	}
	if TestHookAfterTripRowForUpdate != nil {
		TestHookAfterTripRowForUpdate(tripID)
	}
}
