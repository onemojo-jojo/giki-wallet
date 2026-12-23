package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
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

func TestHoldSeatsHandlerReturnsTripFullConflict(t *testing.T) {
	fixture, pool, svc := setupBookingErrorsTest(t, 0)
	h := NewHandler(svc, nil, mockTurnstileVerifier{})

	payload, err := json.Marshal(fixture.holdRequest(1))
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/transport/holds", bytes.NewReader(payload))
	req = req.WithContext(auth.WithUser(req.Context(), fixture.userID, fixture.role))
	rec := httptest.NewRecorder()
	h.HoldSeats(rec, req)

	require.Equal(t, http.StatusConflict, rec.Code)
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
	require.Equal(t, "TRIP_FULL", body.Error.Code)
	requireSeatsAndHolds(t, pool, fixture, 0, 0)
}

func TestHoldSeatsRollsBackPartialReservation(t *testing.T) {
	fixture, pool, svc := setupBookingErrorsTest(t, 1)
	ctx := context.Background()

	resp, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, fixture.holdRequest(2))
	require.ErrorIs(t, err, ErrTripFull)
	require.Nil(t, resp)
	requireSeatsAndHolds(t, pool, fixture, 1, 0)

	// The remaining seat must still be bookable.
	resp, err = svc.HoldSeats(ctx, fixture.userID, fixture.role, fixture.holdRequest(1))
	require.NoError(t, err)
	require.Len(t, resp.Holds, 1)
	requireSeatsAndHolds(t, pool, fixture, 0, 1)
}

// HoldSeats rejects a request larger than the seats it can see, so a partial
// reservation needs another booking to take a seat after that check. An
// uncommitted booking holds the trip row until HoldSeats is waiting to reserve
// its first seat; committing it leaves one seat for a request of two.
func TestHoldSeatsRollsBackWhenSeatIsTakenMidReservation(t *testing.T) {
	fixture, pool, svc := setupBookingErrorsTest(t, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	otherBooking, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = otherBooking.Rollback(context.Background()) }()
	var otherPID int32
	require.NoError(t, otherBooking.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&otherPID))
	_, err = otherBooking.Exec(ctx, `UPDATE giki_transport.trip SET available_seats = available_seats - 1 WHERE id = $1`, fixture.tripID)
	require.NoError(t, err)

	result := make(chan error, 1)
	go func() {
		_, holdErr := svc.HoldSeats(ctx, fixture.userID, fixture.role, fixture.holdRequest(2))
		result <- holdErr
	}()

	require.Eventually(t, func() bool {
		var waiting bool
		scanErr := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, otherPID).Scan(&waiting)
		return scanErr == nil && waiting
	}, 10*time.Second, 20*time.Millisecond, "HoldSeats never waited for the trip row")
	require.NoError(t, otherBooking.Commit(ctx))

	require.ErrorIs(t, <-result, ErrTripFull)
	requireSeatsAndHolds(t, pool, fixture, 1, 0)
}

func TestHoldSeatsKeepsStatusAndBusTypeChecks(t *testing.T) {
	for _, tc := range []struct {
		name         string
		seats        int32
		manualStatus string
		role         string
		want         error
	}{
		{"wrong bus type on a full trip", 0, "OPEN", "EMPLOYEE", ErrBusTypeMismatch},
		{"wrong bus type on an open trip", 1, "OPEN", "EMPLOYEE", ErrBusTypeMismatch},
		{"closed trip with seats", 1, "CLOSED", "STUDENT", ErrTripNotOpen},
		{"cancelled trip without seats", 0, "CANCELLED", "STUDENT", ErrTripNotOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, pool, svc := setupBookingErrorsTest(t, tc.seats)
			ctx := context.Background()
			_, err := pool.Exec(ctx, `UPDATE giki_transport.trip SET manual_status = $2 WHERE id = $1`, fixture.tripID, tc.manualStatus)
			require.NoError(t, err)

			_, err = svc.HoldSeats(ctx, fixture.userID, tc.role, fixture.holdRequest(1))
			require.ErrorIs(t, err, tc.want)
			requireSeatsAndHolds(t, pool, fixture, tc.seats, 0)
		})
	}
}

func TestConfirmBatchReturnsErrHoldExpiredWhenHoldExpired(t *testing.T) {
	fixture, pool, svc := setupBookingErrorsTest(t, 1)
	ctx := context.Background()

	resp, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, fixture.holdRequest(1))
	require.NoError(t, err)
	require.Len(t, resp.Holds, 1)
	holdID := resp.Holds[0].HoldID
	_, err = pool.Exec(ctx, `UPDATE giki_transport.trip_holds SET expires_at = now() - interval '1 minute' WHERE id = $1`, holdID)
	require.NoError(t, err)

	_, err = svc.ConfirmBatch(ctx, fixture.userID, "TRANSPORT_ADMIN", []ConfirmItem{{
		HoldID:        holdID,
		PassengerName: "Booking Errors",
	}})
	require.ErrorIs(t, err, ErrHoldExpired)

	var tickets int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.tickets WHERE trip_id = $1`, fixture.tripID).Scan(&tickets))
	require.Zero(t, tickets)
}

func setupBookingErrorsTest(t *testing.T, availableSeats int32) (bookingErrorsFixture, *pgxpool.Pool, *Service) {
	t.Helper()
	pool := openQuotaTestPool(t)
	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	fixture := seedBookingErrorsFixture(t, context.Background(), pool, token, availableSeats)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupBookingErrorsFixture(t, ctx, pool, fixture)
	})
	return fixture, pool, NewService(pool, nil, nil, mustKarachi(t))
}

func (f bookingErrorsFixture) holdRequest(count int) HoldSeatsRequest {
	return HoldSeatsRequest{
		TripID:        f.tripID,
		Count:         count,
		PickupStopID:  f.pickupStopID,
		DropoffStopID: f.dropoffStopID,
	}
}

func requireSeatsAndHolds(t *testing.T, pool *pgxpool.Pool, fixture bookingErrorsFixture, wantSeats int32, wantHolds int) {
	t.Helper()
	ctx := context.Background()
	var seats int32
	require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id = $1`, fixture.tripID).Scan(&seats))
	require.Equal(t, wantSeats, seats)
	var holds int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id = $1`, fixture.tripID).Scan(&holds))
	require.Equal(t, wantHolds, holds)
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
		INSERT INTO giki_transport.trip_stops (trip_id, stop_id, sequence_order)
		VALUES ($1, $2, 1), ($1, $3, 2)
	`, fixture.tripID, fixture.pickupStopID, fixture.dropoffStopID)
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
