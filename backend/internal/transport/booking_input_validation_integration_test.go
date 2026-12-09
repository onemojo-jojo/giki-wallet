package transport

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type bookingValidationFixture struct {
	runID                              string
	tripID                             uuid.UUID
	stopIDs                            [3]uuid.UUID
	routeID                            uuid.UUID
	userID                             uuid.UUID
	role                               string
	allowDependent                     bool
	weeklyLimit                        int32
	availableSeats                     int32
	seededWeeklyUsage                  int64
	invalidStopID                      uuid.UUID
}

func TestBookingInputValidationHoldSeatsIntegration(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]

	fixture := seedBookingValidationFixture(t, ctx, pool, runID, true, 2, 2, 0)
	t.Cleanup(func() { cleanupBookingValidationFixture(t, pool, fixture) })

	svc := NewService(pool, wallet.NewService(pool, "integration-test-ledger-secret"), worker.NewWorker(pool, nil), loc)
	baseReq := HoldSeatsRequest{
		TripID:        fixture.tripID,
		PickupStopID:  fixture.stopIDs[0],
		DropoffStopID: fixture.stopIDs[2],
		Count:         1,
	}

	t.Run("zero count", func(t *testing.T) {
		req := baseReq
		req.Count = 0
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, req)
		require.ErrorIs(t, err, ErrInvalidHoldCount)
	})

	t.Run("negative count", func(t *testing.T) {
		req := baseReq
		req.Count = -1
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, req)
		require.ErrorIs(t, err, ErrInvalidHoldCount)
	})

	t.Run("quota exceeded", func(t *testing.T) {
		req := baseReq
		req.Count = 3
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, req)
		require.ErrorIs(t, err, ErrQuotaExceeded)
	})

	t.Run("trip full", func(t *testing.T) {
		fixtureFull := seedBookingValidationFixture(t, ctx, pool, runID[:10]+"f", true, 10, 2, 0)
		t.Cleanup(func() { cleanupBookingValidationFixture(t, pool, fixtureFull) })
		req := HoldSeatsRequest{
			TripID:        fixtureFull.tripID,
			PickupStopID:  fixtureFull.stopIDs[0],
			DropoffStopID: fixtureFull.stopIDs[2],
			Count:         3,
		}
		_, err := svc.HoldSeats(ctx, fixtureFull.userID, fixtureFull.role, req)
		require.ErrorIs(t, err, ErrTripFull)
	})

	t.Run("invalid pickup stop", func(t *testing.T) {
		req := baseReq
		req.PickupStopID = fixture.invalidStopID
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, req)
		require.ErrorIs(t, err, ErrInvalidTripStop)
	})

	t.Run("invalid dropoff stop", func(t *testing.T) {
		req := baseReq
		req.DropoffStopID = fixture.invalidStopID
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, req)
		require.ErrorIs(t, err, ErrInvalidTripStop)
	})

	t.Run("pickup not before dropoff", func(t *testing.T) {
		req := baseReq
		req.PickupStopID = fixture.stopIDs[2]
		req.DropoffStopID = fixture.stopIDs[0]
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, req)
		require.ErrorIs(t, err, ErrInvalidTripStop)
	})

	t.Run("valid hold", func(t *testing.T) {
		_, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, baseReq)
		require.NoError(t, err)
	})
}

func TestBookingInputValidationConfirmBatchIntegration(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]

	fixture := seedBookingValidationFixture(t, ctx, pool, runID, false, 5, 5, 0)
	t.Cleanup(func() { cleanupBookingValidationFixture(t, pool, fixture) })

	svc := NewService(pool, wallet.NewService(pool, "integration-test-ledger-secret"), worker.NewWorker(pool, nil), loc)

	holdResp, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, HoldSeatsRequest{
		TripID:        fixture.tripID,
		PickupStopID:  fixture.stopIDs[0],
		DropoffStopID: fixture.stopIDs[2],
		Count:         1,
	})
	require.NoError(t, err)
	require.Len(t, holdResp.Holds, 1)
	holdID := holdResp.Holds[0].HoldID

	t.Run("invalid relation", func(t *testing.T) {
		_, err := svc.ConfirmBatch(ctx, fixture.userID, fixture.role, []ConfirmItem{{
			HoldID:            holdID,
			PassengerName:     "Valid User",
			PassengerRelation: "COUSIN",
		}})
		require.ErrorIs(t, err, ErrInvalidPassengerRelation)
		require.Equal(t, 1, countHolds(t, ctx, pool, holdID))
		require.Equal(t, 0, countTicketsForUser(t, ctx, pool, fixture.userID))
	})

	t.Run("empty passenger name", func(t *testing.T) {
		_, err := svc.ConfirmBatch(ctx, fixture.userID, fixture.role, []ConfirmItem{{
			HoldID:            holdID,
			PassengerName:     "   ",
			PassengerRelation: "SELF",
		}})
		require.ErrorIs(t, err, ErrInvalidPassengerName)
		require.Equal(t, 1, countHolds(t, ctx, pool, holdID))
	})

	t.Run("dependent booking disallowed", func(t *testing.T) {
		_, err := svc.ConfirmBatch(ctx, fixture.userID, fixture.role, []ConfirmItem{{
			HoldID:            holdID,
			PassengerName:     "Dependent Guest",
			PassengerRelation: "SPOUSE",
		}})
		require.ErrorIs(t, err, ErrDependentBookingNotAllowed)
		require.Equal(t, 1, countHolds(t, ctx, pool, holdID))
	})

	allowedFixture := seedBookingValidationFixture(t, ctx, pool, runID[:10]+"a", true, 5, 5, 0)
	t.Cleanup(func() { cleanupBookingValidationFixture(t, pool, allowedFixture) })
	allowedHold, err := svc.HoldSeats(ctx, allowedFixture.userID, allowedFixture.role, HoldSeatsRequest{
		TripID:        allowedFixture.tripID,
		PickupStopID:  allowedFixture.stopIDs[0],
		DropoffStopID: allowedFixture.stopIDs[2],
		Count:         1,
	})
	require.NoError(t, err)

	t.Run("valid dependent booking", func(t *testing.T) {
		resp, err := svc.ConfirmBatch(ctx, allowedFixture.userID, allowedFixture.role, []ConfirmItem{{
			HoldID:            allowedHold.Holds[0].HoldID,
			PassengerName:     "Dependent Child",
			PassengerRelation: "CHILD",
		}})
		require.NoError(t, err)
		require.Len(t, resp.Tickets, 1)
		require.Equal(t, 0, countHolds(t, ctx, pool, allowedHold.Holds[0].HoldID))
		require.Equal(t, 1, countTicketsForUser(t, ctx, pool, allowedFixture.userID))
	})

	t.Run("valid self booking", func(t *testing.T) {
		resp, err := svc.ConfirmBatch(ctx, fixture.userID, fixture.role, []ConfirmItem{{
			HoldID:            holdID,
			PassengerName:     "  Self Passenger  ",
			PassengerRelation: "self",
		}})
		require.NoError(t, err)
		require.Len(t, resp.Tickets, 1)
		require.Equal(t, 0, countHolds(t, ctx, pool, holdID))
	})
}

func seedBookingValidationFixture(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	runID string,
	allowDependent bool,
	weeklyLimit int32,
	availableSeats int32,
	seededUsage int64,
) bookingValidationFixture {
	t.Helper()

	role := "B" + strings.ReplaceAll(runID, "-", "")
	if len(role) > 20 {
		role = role[:20]
	}
	fixture := bookingValidationFixture{
		runID:          runID,
		role:           role,
		allowDependent: allowDependent,
		weeklyLimit:    weeklyLimit,
		availableSeats: availableSeats,
		invalidStopID:  uuid.New(),
	}

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	for i := 0; i < 3; i++ {
		require.NoError(t, tx.QueryRow(ctx, `
			INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id
		`, fmt.Sprintf("Booking validation stop %s-%d", runID, i)).Scan(&fixture.stopIDs[i]))
	}

	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "Booking validation route "+runID, fixture.stopIDs[0], fixture.stopIDs[2]).Scan(&fixture.routeID))

	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time,
			booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status, base_price
		) VALUES (
			$1, now() + interval '2 days',
			0, 0,
			'OUTBOUND', $2, $3, $3, 'OPEN', 1000
		) RETURNING id
	`, fixture.routeID, role, availableSeats).Scan(&fixture.tripID))

	for seq, stopID := range fixture.stopIDs {
		_, err = tx.Exec(ctx, `
			INSERT INTO giki_transport.trip_stops (trip_id, stop_id, sequence_order) VALUES ($1, $2, $3)
		`, fixture.tripID, stopID, seq+1)
		require.NoError(t, err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ($1, 'OUTBOUND', $2, $3)
	`, role, weeklyLimit, allowDependent)
	require.NoError(t, err)

	fixture.userID = insertTestUser(t, ctx, tx,
		"Booking Validation "+runID,
		fmt.Sprintf("booking-validation-%s@example.test", runID),
		runID+"01",
	)

	for i := int64(0); i < seededUsage; i++ {
		_, err = tx.Exec(ctx, `
			INSERT INTO giki_transport.tickets (
				trip_id, user_id, serial_no, ticket_code,
				pickup_stop_id, dropoff_stop_id,
				passenger_name, passenger_relation, status, price_paid
			) VALUES ($1, $2, $3, $4, $5, $6, 'Seed', 'SELF', 'CONFIRMED', 1000)
		`, fixture.tripID, fixture.userID, i+1, fmt.Sprintf("%05d", i+1), fixture.stopIDs[0], fixture.stopIDs[2])
		require.NoError(t, err)
	}

	require.NoError(t, tx.Commit(ctx))
	return fixture
}

func cleanupBookingValidationFixture(t *testing.T, pool *pgxpool.Pool, fixture bookingValidationFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	exec := func(sql string, args ...any) {
		t.Helper()
		_, execErr := tx.Exec(ctx, sql, args...)
		require.NoError(t, execErr)
	}

	exec(`DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.trip_stops WHERE trip_id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.trip WHERE id = $1`, fixture.tripID)
	exec(`DELETE FROM giki_transport.routes WHERE id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.stops WHERE id = ANY($1::uuid[])`, fixture.stopIDs[:])
	exec(`DELETE FROM giki_transport.quota_rules WHERE user_role = $1 AND direction = 'OUTBOUND'`, fixture.role)
	exec(`DELETE FROM giki_wallet.users WHERE id = $1`, fixture.userID)
	require.NoError(t, tx.Commit(ctx))
}

func countHolds(t *testing.T, ctx context.Context, pool *pgxpool.Pool, holdID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM giki_transport.trip_holds WHERE id = $1`, holdID).Scan(&count)
	require.NoError(t, err)
	return count
}

func countTicketsForUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var count int
	err := pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM giki_transport.tickets WHERE user_id = $1`, userID).Scan(&count)
	require.NoError(t, err)
	return count
}

func TestBookingInputValidationOverlongFieldsIntegration(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	ctx := context.Background()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")[:16]

	fixture := seedBookingValidationFixture(t, ctx, pool, runID, true, 5, 5, 0)
	t.Cleanup(func() { cleanupBookingValidationFixture(t, pool, fixture) })

	svc := NewService(pool, wallet.NewService(pool, "integration-test-ledger-secret"), worker.NewWorker(pool, nil), loc)
	holdResp, err := svc.HoldSeats(ctx, fixture.userID, fixture.role, HoldSeatsRequest{
		TripID: fixture.tripID, PickupStopID: fixture.stopIDs[0], DropoffStopID: fixture.stopIDs[2], Count: 1,
	})
	require.NoError(t, err)

	longName := strings.Repeat("n", 101)
	_, err = svc.ConfirmBatch(ctx, fixture.userID, fixture.role, []ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: longName, PassengerRelation: "SELF",
	}})
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, ErrInvalidPassengerName.Code, appErr.Code)

	longRelation := strings.Repeat("X", 21)
	_, err = svc.ConfirmBatch(ctx, fixture.userID, fixture.role, []ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: "Valid", PassengerRelation: longRelation,
	}})
	require.Error(t, err)
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, ErrInvalidPassengerRelation.Code, appErr.Code)
}