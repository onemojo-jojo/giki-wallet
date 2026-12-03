package transport

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type tripStatusFixture struct {
	runID         string
	routeID       uuid.UUID
	pickupStopID  uuid.UUID
	dropoffStopID uuid.UUID
	tripID        uuid.UUID
	userID        uuid.UUID
	departure     time.Time
}

// seedTripStatusFixture inserts a trip with manual OPEN and the given departure relative to now().
func seedTripStatusFixture(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	departureOffset time.Duration,
	openOffsetMinutes, closeOffsetMinutes int32,
) tripStatusFixture {
	t.Helper()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	fixture := tripStatusFixture{runID: token}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()

	err = tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`,
		"trip-status pickup "+token).Scan(&fixture.pickupStopID)
	require.NoError(t, err)
	err = tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`,
		"trip-status dropoff "+token).Scan(&fixture.dropoffStopID)
	require.NoError(t, err)
	err = tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "trip-status route "+token, fixture.pickupStopID, fixture.dropoffStopID).Scan(&fixture.routeID)
	require.NoError(t, err)

	err = tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time,
			booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status
		) VALUES (
			$1, NOW() + $2::interval,
			$3, $4,
			'OUTBOUND', 'STUDENT', 50, 50, 'OPEN'
		) RETURNING id, departure_time
	`, fixture.routeID, fmt.Sprintf("%f seconds", departureOffset.Seconds()), openOffsetMinutes, closeOffsetMinutes).
		Scan(&fixture.tripID, &fixture.departure)
	require.NoError(t, err)

	fixture.userID = insertTestUser(t, ctx, tx,
		"Trip Status "+token,
		"trip-status-"+token+"@example.test",
		token[:20],
	)

	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('STUDENT', 'OUTBOUND', 10, false)
		ON CONFLICT (user_role, direction) DO NOTHING
	`)
	require.NoError(t, err)

	require.NoError(t, tx.Commit(ctx))
	return fixture
}

func cleanupTripStatusFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture tripStatusFixture) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()

	exec := func(sql string, args ...any) {
		t.Helper()
		_, execErr := tx.Exec(ctx, sql, args...)
		require.NoError(t, execErr)
	}

	exec(`DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.trip_holds WHERE user_id = $1`, fixture.userID)
	exec(`DELETE FROM giki_transport.trip_stops WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.trip WHERE id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_wallet.users WHERE id = $1`, fixture.userID)
	exec(`DELETE FROM giki_transport.route_master_stops WHERE route_id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.route_weekly_schedules WHERE route_id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.routes WHERE id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.stops WHERE id = $1`, fixture.pickupStopID)
	exec(`DELETE FROM giki_transport.stops WHERE id = $1`, fixture.dropoffStopID)

	require.NoError(t, tx.Commit(ctx))
}

func TestForceOpenTripAfterDeparture_ComputedStatusClosed(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()

	// Departed two days ago; close offset cannot override time.
	fixture := seedTripStatusFixture(t, ctx, pool, -48*time.Hour, 24*60, 60)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupTripStatusFixture(t, cleanupCtx, pool, fixture)
	})

	q := transport_db.New(pool)
	trip, err := q.GetTrip(ctx, fixture.tripID)
	require.NoError(t, err)
	require.Equal(t, "CLOSED", trip.ComputedStatus)
}

func TestForceOpenTripAfterDeparture_WeeklySummaryClosed(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()

	fixture := seedTripStatusFixture(t, ctx, pool, -48*time.Hour, 24*60, 60)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupTripStatusFixture(t, cleanupCtx, pool, fixture)
	})

	var weekStart, weekEnd time.Time
	err := pool.QueryRow(ctx, `
		SELECT date_trunc('week', $1::timestamptz),
		       date_trunc('week', $1::timestamptz) + interval '7 days'
	`, fixture.departure).Scan(&weekStart, &weekEnd)
	require.NoError(t, err)

	q := transport_db.New(pool)
	rows, err := q.GetTripsForWeekWithStops(ctx, transport_db.GetTripsForWeekWithStopsParams{
		DepartureTime:   weekStart,
		DepartureTime_2: weekEnd,
	})
	require.NoError(t, err)

	var found bool
	for _, row := range rows {
		if row.TripID != fixture.tripID {
			continue
		}
		found = true
		require.Equal(t, "CLOSED", row.Status)
	}
	require.True(t, found, "expected trip in weekly summary window")
}

func TestForceOpenTripBeforeOpenOffset_RemainsOpen(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()

	// Departs in ten days; normal open window starts seven days before departure (we are in SCHEDULED).
	fixture := seedTripStatusFixture(t, ctx, pool, 10*24*time.Hour, 7*24*60, 60)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupTripStatusFixture(t, cleanupCtx, pool, fixture)
	})

	q := transport_db.New(pool)
	trip, err := q.GetTrip(ctx, fixture.tripID)
	require.NoError(t, err)
	require.Equal(t, "OPEN", trip.ComputedStatus)
}

func TestHoldSeatsAfterCloseCutoff_TripNotOpen(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	svc := NewService(pool, nil, nil, loc)
	ctx := context.Background()

	// Departure in one hour; booking closed three hours before departure (well past close cutoff).
	fixture := seedTripStatusFixture(t, ctx, pool, time.Hour, 7*24*60, 180)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupTripStatusFixture(t, cleanupCtx, pool, fixture)
	})

	q := transport_db.New(pool)
	trip, err := q.GetTrip(ctx, fixture.tripID)
	require.NoError(t, err)
	require.Equal(t, "CLOSED", trip.ComputedStatus)

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_, holdErr := svc.HoldSeats(reqCtx, fixture.userID, "STUDENT", HoldSeatsRequest{
		TripID:        fixture.tripID,
		Count:         1,
		PickupStopID:  fixture.pickupStopID,
		DropoffStopID: fixture.dropoffStopID,
	})
	require.ErrorIs(t, holdErr, ErrTripNotOpen)
}
