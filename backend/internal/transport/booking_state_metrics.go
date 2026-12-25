package transport

import (
	"context"

	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
)

var (
	stateExpiredHolds = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_booking_expired_holds",
		Help: "Expired seat holds that have not been released.",
	})
	stateExpiredHoldAge = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_booking_expired_hold_oldest_seconds",
		Help: "Time since the oldest unreleased hold expired, or 0.",
	})
	stateSeatMismatch = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_booking_seat_mismatch_trips",
		Help: "Upcoming trips whose free seats differ from capacity minus tickets and holds.",
	}, []string{"kind"})
	stateRefreshed = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_booking_state_refresh_timestamp_seconds",
		Help: "Last time the booking state metrics were read from the database.",
	})
)

// BookingCollectors returns the booking metrics for registration.
func BookingCollectors() []prometheus.Collector {
	return []prometheus.Collector{bookingRequests, bookingDuration, bookingsRunning,
		stateExpiredHolds, stateExpiredHoldAge, stateSeatMismatch, stateRefreshed}
}

// RunBookingStateMetrics refreshes the state metrics every minute until ctx ends.
func RunBookingStateMetrics(ctx context.Context, databaseURL string) {
	monitoring.RunStateReader(ctx, databaseURL, "booking", refreshBookingState)
}

type bookingState struct {
	expiredHolds     float64
	oldestExpiredAge float64
	tooManyFree      float64 // could sell more seats than the bus has
	tooFewFree       float64 // seats that nobody can book
}

// One statement sees one snapshot, and bookings change seats, holds and tickets in one
// transaction, so a booking in progress is not a mismatch. Cancelled trips are left out
// because cancelling a trip does not return its seats.
const bookingStateSQL = `
SELECT holds.n, holds.oldest, seats.too_many, seats.too_few
FROM (SELECT count(*)::float8 AS n,
             COALESCE(EXTRACT(EPOCH FROM NOW() - min(expires_at)), 0)::float8 AS oldest
      FROM giki_transport.trip_holds
      WHERE expires_at < NOW()) holds,
     (SELECT count(*) FILTER (WHERE available_seats > expected)::float8 AS too_many,
             count(*) FILTER (WHERE available_seats < expected)::float8 AS too_few
      FROM (SELECT t.available_seats,
                   t.total_capacity
                   - (SELECT count(*) FROM giki_transport.tickets k WHERE k.trip_id = t.id AND k.status = 'CONFIRMED')
                   - (SELECT count(*) FROM giki_transport.trip_holds h WHERE h.trip_id = t.id) AS expected
            FROM giki_transport.trip t
            WHERE t.departure_time > NOW()
              AND t.manual_status IS DISTINCT FROM 'CANCELLED') trips) seats`

func readBookingState(ctx context.Context, tx pgx.Tx) (state bookingState, err error) {
	err = tx.QueryRow(ctx, bookingStateSQL).Scan(
		&state.expiredHolds, &state.oldestExpiredAge, &state.tooManyFree, &state.tooFewFree)
	return state, err
}

func refreshBookingState(ctx context.Context, tx pgx.Tx) error {
	state, err := readBookingState(ctx, tx)
	if err != nil {
		return err
	}
	stateExpiredHolds.Set(state.expiredHolds)
	stateExpiredHoldAge.Set(state.oldestExpiredAge)
	stateSeatMismatch.WithLabelValues("too_many_free").Set(state.tooManyFree)
	stateSeatMismatch.WithLabelValues("too_few_free").Set(state.tooFewFree)
	stateRefreshed.SetToCurrentTime()
	return nil
}
