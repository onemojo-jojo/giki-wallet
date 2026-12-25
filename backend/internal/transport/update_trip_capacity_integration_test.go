package transport

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type tripCapacityFixture struct {
	runID         string
	role          string
	tripID        uuid.UUID
	routeID       uuid.UUID
	pickupStopID  uuid.UUID
	dropoffStopID uuid.UUID
	userID        uuid.UUID
}

func TestUpdateTripCapacityPostgreSQL(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	svc := NewService(pool, nil, nil, loc)
	ctx := context.Background()

	t.Run("reject below confirmed tickets only", func(t *testing.T) {
		fix := seedTripCapacityFixture(t, ctx, pool, 40, 10)
		t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

		insertConfirmedTickets(t, ctx, pool, fix, 30)
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
		req.TotalCapacity = 25

		err := svc.UpdateTrip(ctx, fix.tripID, req)
		requireConflict(t, err)
	})

	t.Run("reject below confirmed plus outstanding holds", func(t *testing.T) {
		fix := seedTripCapacityFixture(t, ctx, pool, 40, 0)
		t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

		insertConfirmedTickets(t, ctx, pool, fix, 30)
		insertActiveHolds(t, ctx, pool, fix, 10, 30*time.Minute)
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
		req.TotalCapacity = 32

		err := svc.UpdateTrip(ctx, fix.tripID, req)
		requireConflict(t, err)
		// The frontend shows this text only if it matches the approved wording in errors.ts.
		require.ErrorContains(t, err, "cannot reduce capacity to 32: 30 confirmed ticket(s) and 10 outstanding hold(s) require at least 40 seat(s)")
	})

	t.Run("valid reduction with holds recomputes available seats", func(t *testing.T) {
		fix := seedTripCapacityFixture(t, ctx, pool, 40, 0)
		t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

		insertConfirmedTickets(t, ctx, pool, fix, 30)
		insertActiveHolds(t, ctx, pool, fix, 10, 30*time.Minute)
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
		req.TotalCapacity = 42

		require.NoError(t, svc.UpdateTrip(ctx, fix.tripID, req))

		capacity, available := readTripSeatCounts(t, ctx, pool, fix.tripID)
		require.Equal(t, int32(42), capacity)
		require.Equal(t, int32(2), available)
	})

	t.Run("increase capacity recomputes available seats", func(t *testing.T) {
		fix := seedTripCapacityFixture(t, ctx, pool, 40, 5)
		t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

		insertConfirmedTickets(t, ctx, pool, fix, 30)
		insertActiveHolds(t, ctx, pool, fix, 5, 30*time.Minute)
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
		req.TotalCapacity = 50

		require.NoError(t, svc.UpdateTrip(ctx, fix.tripID, req))

		capacity, available := readTripSeatCounts(t, ctx, pool, fix.tripID)
		require.Equal(t, int32(50), capacity)
		require.Equal(t, int32(15), available)
	})

	t.Run("expired unreleased holds still reserve seats", func(t *testing.T) {
		fix := seedTripCapacityFixture(t, ctx, pool, 40, 10)
		t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

		insertConfirmedTickets(t, ctx, pool, fix, 30)
		insertActiveHolds(t, ctx, pool, fix, 8, -time.Minute)
		insertActiveHolds(t, ctx, pool, fix, 2, 30*time.Minute)
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
		req.TotalCapacity = 33

		err := svc.UpdateTrip(ctx, fix.tripID, req)
		requireConflict(t, err)
	})

	t.Run("after reaper releases expired holds only outstanding rows count", func(t *testing.T) {
		fix := seedTripCapacityFixture(t, ctx, pool, 40, 10)
		t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

		insertConfirmedTickets(t, ctx, pool, fix, 30)
		expiredHoldIDs := insertActiveHoldsReturningIDs(t, ctx, pool, fix, 8, -time.Minute)
		insertActiveHolds(t, ctx, pool, fix, 2, 30*time.Minute)
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		for _, holdID := range expiredHoldIDs {
			require.NoError(t, cleanupSingleHold(ctx, pool, svc.q, holdID, fix.tripID))
		}
		syncTripAvailableSeats(t, ctx, pool, fix.tripID)

		req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
		req.TotalCapacity = 33

		require.NoError(t, svc.UpdateTrip(ctx, fix.tripID, req))

		capacity, available := readTripSeatCounts(t, ctx, pool, fix.tripID)
		require.Equal(t, int32(33), capacity)
		require.Equal(t, int32(1), available)
	})
}

func TestUpdateTripExpiredUnreleasedHoldThenReaperPostgreSQL(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	svc := NewService(pool, nil, nil, loc)
	q := svc.q
	ctx := context.Background()

	fix := seedTripCapacityFixture(t, ctx, pool, 40, 40)
	t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

	insertConfirmedTickets(t, ctx, pool, fix, 30)
	syncTripAvailableSeats(t, ctx, pool, fix.tripID)

	_, err := svc.HoldSeats(ctx, fix.userID, fix.role, HoldSeatsRequest{
		TripID:        fix.tripID,
		PickupStopID:  fix.pickupStopID,
		DropoffStopID: fix.dropoffStopID,
		Count:         1,
	})
	require.NoError(t, err)

	var expiredHoldID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT id FROM giki_transport.trip_holds WHERE trip_id = $1 ORDER BY created_at DESC LIMIT 1
	`, fix.tripID).Scan(&expiredHoldID))
	_, err = pool.Exec(ctx, `
		UPDATE giki_transport.trip_holds
		SET expires_at = statement_timestamp() - interval '1 minute'
		WHERE id = $1
	`, expiredHoldID)
	require.NoError(t, err)

	capacity, available := readTripSeatCounts(t, ctx, pool, fix.tripID)
	require.Equal(t, int32(40), capacity)
	require.Equal(t, int32(9), available)

	req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
	req.TotalCapacity = 32
	require.NoError(t, svc.UpdateTrip(ctx, fix.tripID, req))

	capacity, available = readTripSeatCounts(t, ctx, pool, fix.tripID)
	require.Equal(t, int32(32), capacity)
	require.Equal(t, int32(1), available)

	require.NoError(t, cleanupSingleHold(ctx, pool, q, expiredHoldID, fix.tripID))

	capacity, available = readTripSeatCounts(t, ctx, pool, fix.tripID)
	confirmed, holds := countTripSeatReservations(t, ctx, pool, fix.tripID)
	require.Equal(t, int64(30), confirmed)
	require.Equal(t, int64(0), holds)
	require.Equal(t, int32(32), capacity)
	require.Equal(t, int32(2), available)
	require.Equal(t, int64(capacity), confirmed+holds+int64(available))

	_, err = svc.HoldSeats(ctx, fix.userID, fix.role, HoldSeatsRequest{
		TripID:        fix.tripID,
		PickupStopID:  fix.pickupStopID,
		DropoffStopID: fix.dropoffStopID,
		Count:         3,
	})
	require.ErrorIs(t, err, ErrTripFull)
	confirmed, holds = countTripSeatReservations(t, ctx, pool, fix.tripID)
	capacity, available = readTripSeatCounts(t, ctx, pool, fix.tripID)
	require.Equal(t, int64(30), confirmed)
	require.Equal(t, int64(0), holds)
	require.Equal(t, int32(2), available)
	requireTripAccounting(t, ctx, pool, fix.tripID)

	_, err = svc.HoldSeats(ctx, fix.userID, fix.role, HoldSeatsRequest{
		TripID:        fix.tripID,
		PickupStopID:  fix.pickupStopID,
		DropoffStopID: fix.dropoffStopID,
		Count:         2,
	})
	require.NoError(t, err)

	requireTripAccounting(t, ctx, pool, fix.tripID)
}

func TestUpdateTripConcurrentWithHoldSeatsPostgreSQL(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	svc := NewService(pool, nil, nil, loc)
	ctx := context.Background()

	fix := seedTripCapacityFixture(t, ctx, pool, 10, 10)
	t.Cleanup(func() { cleanupTripCapacityFixture(t, ctx, pool, fix) })

	insertActiveHolds(t, ctx, pool, fix, 6, 30*time.Minute)
	syncTripAvailableSeats(t, ctx, pool, fix.tripID)

	req := loadUpdateTripRequest(t, ctx, pool, fix.tripID, loc)
	req.TotalCapacity = 8

	var (
		uErr, hErr error
		errMu      sync.Mutex
		wg         sync.WaitGroup
		start      = make(chan struct{})
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		err := svc.UpdateTrip(ctx, fix.tripID, req)
		errMu.Lock()
		uErr = err
		errMu.Unlock()
	}()
	go func() {
		defer wg.Done()
		<-start
		_, err := svc.HoldSeats(ctx, fix.userID, fix.role, HoldSeatsRequest{
			TripID:        fix.tripID,
			PickupStopID:  fix.pickupStopID,
			DropoffStopID: fix.dropoffStopID,
			Count:         4,
		})
		errMu.Lock()
		hErr = err
		errMu.Unlock()
	}()
	close(start)
	wg.Wait()

	requireCapacityInvariant(t, ctx, pool, fix.tripID)

	if uErr != nil && hErr != nil {
		t.Fatalf("both UpdateTrip and HoldSeats failed: update=%v hold=%v", uErr, hErr)
	}
	if uErr == nil && hErr == nil {
		t.Fatal("expected a capacity conflict between UpdateTrip and HoldSeats, but both succeeded")
	}
	if uErr != nil {
		requireConflict(t, uErr)
		return
	}
	require.ErrorIs(t, hErr, ErrTripFull, "HoldSeats should not take more seats than capacity allows after a successful update")
}

func seedTripCapacityFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, totalCapacity, availableSeats int) tripCapacityFixture {
	t.Helper()
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()

	fix := tripCapacityFixture{runID: runID, role: "UC" + runID[:10]}
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "cap pickup "+runID).Scan(&fix.pickupStopID))
	require.NoError(t, tx.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "cap dropoff "+runID).Scan(&fix.dropoffStopID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "cap route "+runID, fix.pickupStopID, fix.dropoffStopID).Scan(&fix.routeID))
	require.NoError(t, tx.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status, base_price
		) VALUES (
			$1, now() + interval '2 days', 120, 60, 'OUTBOUND', $2, $3, $4, 'OPEN', 50000
		) RETURNING id
	`, fix.routeID, fix.role, totalCapacity, availableSeats).Scan(&fix.tripID))
	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.trip_stops (trip_id, stop_id, sequence_order)
		VALUES ($1, $2, 1), ($1, $3, 2)
	`, fix.tripID, fix.pickupStopID, fix.dropoffStopID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `
		INSERT INTO giki_transport.quota_rules (user_role, direction, weekly_limit, allow_dependent_booking)
		VALUES ($1, 'OUTBOUND', 50, false)
	`, fix.role)
	require.NoError(t, err)
	fix.userID = insertTestUser(t, ctx, tx,
		"Capacity User",
		fmt.Sprintf("trip-cap-%s@example.test", runID),
		runID[:20],
	)
	require.NoError(t, tx.Commit(ctx))
	return fix
}

func cleanupTripCapacityFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix tripCapacityFixture) {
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

	exec(`DELETE FROM giki_transport.trip_holds WHERE trip_id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.tickets WHERE trip_id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.trip_stops WHERE trip_id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.trip WHERE id = $1`, fix.tripID)
	exec(`DELETE FROM giki_transport.route_weekly_schedules WHERE route_id = $1`, fix.routeID)
	exec(`DELETE FROM giki_transport.route_master_stops WHERE route_id = $1`, fix.routeID)
	exec(`DELETE FROM giki_transport.routes WHERE id = $1`, fix.routeID)
	exec(`DELETE FROM giki_transport.stops WHERE id = $1`, fix.pickupStopID)
	exec(`DELETE FROM giki_transport.stops WHERE id = $1`, fix.dropoffStopID)
	exec(`DELETE FROM giki_transport.quota_rules WHERE user_role = $1 AND direction = 'OUTBOUND'`, fix.role)
	exec(`DELETE FROM giki_wallet.users WHERE id = $1`, fix.userID)
	require.NoError(t, tx.Commit(ctx))
}

func insertConfirmedTickets(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix tripCapacityFixture, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		code := fmt.Sprintf("%04d", 1000+i)
		_, err := pool.Exec(ctx, `
			INSERT INTO giki_transport.tickets (
				trip_id, user_id, serial_no, ticket_code, pickup_stop_id, dropoff_stop_id,
				passenger_name, passenger_relation, status
			) VALUES ($1, $2, $3, $4, $5, $6, $7, 'SELF', 'CONFIRMED')
		`, fix.tripID, fix.userID, i+1, code, fix.pickupStopID, fix.dropoffStopID, fmt.Sprintf("Passenger %d", i+1))
		require.NoError(t, err)
	}
}

func insertActiveHolds(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix tripCapacityFixture, count int, expiresIn time.Duration) {
	t.Helper()
	interval := fmt.Sprintf("%d seconds", int(expiresIn.Seconds()))
	_, err := pool.Exec(ctx, `
		INSERT INTO giki_transport.trip_holds (trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at)
		SELECT $1, $2, $3, $4, statement_timestamp() + $5::interval
		FROM generate_series(1, $6)
	`, fix.tripID, fix.userID, fix.pickupStopID, fix.dropoffStopID, interval, count)
	require.NoError(t, err)
}

func insertActiveHoldsReturningIDs(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fix tripCapacityFixture, count int, expiresIn time.Duration) []uuid.UUID {
	t.Helper()
	interval := fmt.Sprintf("%d seconds", int(expiresIn.Seconds()))
	rows, err := pool.Query(ctx, `
		INSERT INTO giki_transport.trip_holds (trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at)
		SELECT $1, $2, $3, $4, statement_timestamp() + $5::interval
		FROM generate_series(1, $6)
		RETURNING id
	`, fix.tripID, fix.userID, fix.pickupStopID, fix.dropoffStopID, interval, count)
	require.NoError(t, err)
	defer rows.Close()

	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	require.Len(t, ids, count)
	return ids
}

func syncTripAvailableSeats(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) {
	t.Helper()
	confirmed, holds := countTripSeatReservations(t, ctx, pool, tripID)
	var totalCapacity int32
	require.NoError(t, pool.QueryRow(ctx, `SELECT total_capacity FROM giki_transport.trip WHERE id = $1`, tripID).Scan(&totalCapacity))
	remaining := int(totalCapacity) - int(confirmed) - int(holds)
	require.GreaterOrEqual(t, remaining, 0)
	_, err := pool.Exec(ctx, `UPDATE giki_transport.trip SET available_seats = $2 WHERE id = $1`, tripID, remaining)
	require.NoError(t, err)
}

func loadUpdateTripRequest(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID, loc *time.Location) CreateTripRequest {
	t.Helper()
	var (
		routeID                 uuid.UUID
		departure               time.Time
		openOffset, closeOffset int32
		basePrice               int32
		busType, direction      string
		totalCapacity           int32
	)
	err := pool.QueryRow(ctx, `
		SELECT route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes,
		       base_price, bus_type, direction, total_capacity
		FROM giki_transport.trip WHERE id = $1
	`, tripID).Scan(&routeID, &departure, &openOffset, &closeOffset, &basePrice, &busType, &direction, &totalCapacity)
	require.NoError(t, err)
	_ = loc
	return CreateTripRequest{
		RouteID:                   routeID,
		DepartureTime:             departure,
		BookingOpenOffsetMinutes:  openOffset,
		BookingCloseOffsetMinutes: closeOffset,
		TotalCapacity:             int(totalCapacity),
		BasePrice:                 float64(basePrice) / 100,
		BusType:                   busType,
		Direction:                 direction,
	}
}

func readTripSeatCounts(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) (totalCapacity, availableSeats int32) {
	t.Helper()
	err := pool.QueryRow(ctx, `
		SELECT total_capacity, available_seats FROM giki_transport.trip WHERE id = $1
	`, tripID).Scan(&totalCapacity, &availableSeats)
	require.NoError(t, err)
	return totalCapacity, availableSeats
}

func countTripSeatReservations(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) (confirmed, holds int64) {
	t.Helper()
	err := pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM giki_transport.tickets WHERE trip_id = $1 AND status = 'CONFIRMED'),
			(SELECT COUNT(*) FROM giki_transport.trip_holds WHERE trip_id = $1)
	`, tripID).Scan(&confirmed, &holds)
	require.NoError(t, err)
	return confirmed, holds
}

func requireTripAccounting(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) {
	t.Helper()
	capacity, available := readTripSeatCounts(t, ctx, pool, tripID)
	confirmed, holds := countTripSeatReservations(t, ctx, pool, tripID)
	require.Equal(t, int64(capacity), confirmed+holds+int64(available),
		"confirmed + outstanding holds + available must equal total capacity")
}

func requireCapacityInvariant(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tripID uuid.UUID) {
	t.Helper()
	requireTripAccounting(t, ctx, pool, tripID)
	confirmed, holds := countTripSeatReservations(t, ctx, pool, tripID)
	capacity, _ := readTripSeatCounts(t, ctx, pool, tripID)
	require.LessOrEqual(t, confirmed+holds, int64(capacity), "confirmed+holds must not exceed total capacity")
}

func requireConflict(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, commonerrors.ErrConflict.Code, appErr.Code)
}
