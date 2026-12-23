package transport

import (
	"net/http"

	"github.com/hash-walker/giki-wallet/internal/common/errors"
)

var (
	// Route Errors
	ErrRouteNotFound  = errors.New("ROUTE_NOT_FOUND", http.StatusNotFound, "Route not found")
	ErrInvalidRouteID = errors.New("INVALID_ROUTE_ID", http.StatusBadRequest, "Invalid route ID format")

	// Trip Errors
	ErrTripNotFound         = errors.New("TRIP_NOT_FOUND", http.StatusNotFound, "Trip not found")
	ErrTripCreationFailed   = errors.New("TRIP_CREATION_FAILED", http.StatusInternalServerError, "Failed to create trip")
	ErrNoSeatsAvailable     = errors.New("NO_SEATS_AVAILABLE", http.StatusConflict, "No seats available")
	ErrTripFull             = errors.New("TRIP_FULL", http.StatusConflict, "Trip is full")
	ErrHoldExpired          = errors.New("HOLD_EXPIRED", http.StatusConflict, "Hold has expired")
	ErrTicketNotFound       = errors.New("TICKET_NOT_FOUND", http.StatusNotFound, "Ticket not found")
	ErrRefundFailed         = errors.New("REFUND_FAILED", http.StatusInternalServerError, "Failed to process refund")
	ErrNoWeekTripsAvailable = errors.New("NO_WEEK_TRIPS_AVAILABLE", http.StatusConflict, "No week trips available")

	ErrQuotaExceeded              = errors.New("QUOTA_EXCEEDED", http.StatusConflict, "Weekly booking quota exceeded")
	ErrNoQuotaPolicy              = errors.New("NO_QUOTA_POLICY", http.StatusInternalServerError, "No quota policy found for user role")
	ErrInvalidPassengerName       = errors.New("INVALID_PASSENGER_NAME", http.StatusBadRequest, "Passenger name is required")
	ErrInvalidPassengerRelation   = errors.New("INVALID_PASSENGER_RELATION", http.StatusBadRequest, "Passenger relation is invalid")
	ErrDependentBookingNotAllowed = errors.New("DEPENDENT_BOOKING_NOT_ALLOWED", http.StatusBadRequest, "Dependent bookings are not allowed for this role")
	ErrInvalidTripStop            = errors.New("INVALID_TRIP_STOP", http.StatusBadRequest, "Pickup and dropoff must be valid stops on this trip")
	ErrInvalidHoldCount           = errors.New("INVALID_HOLD_COUNT", http.StatusBadRequest, "Hold count must be at least 1")
	ErrCancellationClosed         = errors.New("CANCELLATION_CLOSED", http.StatusConflict, "Cancellation window has closed")

	ErrBusTypeMismatch = errors.New("BUS_TYPE_MISMATCH", http.StatusForbidden, "User role must match trip bus type")
	ErrTripNotOpen     = errors.New("TRIP_NOT_OPEN", http.StatusConflict, "Trip is not open for booking")
	ErrTripHasBookings = errors.New("TRIP_HAS_BOOKINGS", http.StatusConflict, "Cannot delete trip with active bookings")
)
