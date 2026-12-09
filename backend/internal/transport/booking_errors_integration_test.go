package transport

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type bookingErrorsFixture struct {
	userID        uuid.UUID
	tripID        uuid.UUID
	pickupStopID  uuid.UUID
	dropoffStopID uuid.UUID
	routeID       uuid.UUID
	role          string
}

func TestHoldSeatsReturnsErrTripFullWhenNoSeatsAvailable(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()
	loc := mustKarachi(t)
	svc := NewService(pool, nil, nil, loc)

	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	fixture := seedBookingErrorsFixture(t, ctx, pool, token, 0)

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupBookingErrorsFixture(t, cleanupCtx, pool, fixture)
	})

	_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, HoldSeatsRequest{
		TripID:        fixture.tripID,
		Count:         1,
		PickupStopID:  fixture.pickupStopID,
		DropoffStopID: fixture.dropoffStopID,
	})
	require.ErrorIs(t, err, ErrTripFull)
}

func TestConfirmBatchReturnsErrHoldExpiredWhenHoldMissing(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()
	loc := mustKarachi(t)
	svc := NewService(pool, nil, nil, loc)

	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	fixture := seedBookingErrorsFixture(t, ctx, pool, token, 1)

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupBookingErrorsFixture(t, cleanupCtx, pool, fixture)
	})

	missingHoldID := uuid.New()
	_, err := svc.ConfirmBatch(ctx, fixture.userID, "TRANSPORT_ADMIN", []ConfirmItem{{
		HoldID: missingHoldID,
	}})
	require.ErrorIs(t, err, ErrHoldExpired)
}

func seedBookingErrorsFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, runID string, availableSeats int32) bookingErrorsFixture {
	t.Helper()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	fixture := bookingErrorsFixture{role: "STUDENT"}
	err = tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "pickup "+runID).Scan(&fixture.pickupStopID)
	require.NoError(t, err)
	err = tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "dropoff "+runID).Scan(&fixture.dropoffStopID)
	require.NoError(t, err)
	err = tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "route "+runID, fixture.pickupStopID, fixture.dropoffStopID).Scan(&fixture.routeID)
	require.NoError(t, err)
	err = tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time,
			booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status
		) VALUES (
			$1, now() + interval '2 days',
			0, 0,
			'OUTBOUND', 'STUDENT', 10, $2, 'OPEN'
		) RETURNING id
	`, fixture.routeID, availableSeats).Scan(&fixture.tripID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ('STUDENT', 'OUTBOUND', 10, false)
		ON CONFLICT DO NOTHING
	`)
	require.NoError(t, err)
	fixture.userID = insertTestUser(t, ctx, tx,
		"Booking Errors",
		"booking-errors-"+runID+"@example.test",
		runID[:20],
	)
	require.NoError(t, tx.Commit(ctx))
	return fixture
}

func cleanupBookingErrorsFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture bookingErrorsFixture) {
	t.Helper()
	_, err := pool.Exec(ctx, `DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fixture.tripID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fixture.tripID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.trip WHERE id = $1`, fixture.tripID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.routes WHERE id = $1`, fixture.routeID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_transport.stops WHERE id IN ($1, $2)`, fixture.pickupStopID, fixture.dropoffStopID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id = $1`, fixture.userID)
	require.NoError(t, err)
}
