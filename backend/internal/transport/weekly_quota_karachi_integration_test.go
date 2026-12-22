package transport

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

type weeklyQuotaCleanupFixture struct {
	routeID   uuid.UUID
	pickupID  uuid.UUID
	dropoffID uuid.UUID
	userID    uuid.UUID
}

func TestGetWeeklyTicketCountByDirectionKarachiWeekPostgreSQL(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	svc := &Service{loc: loc}
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	userID := insertTestUser(t, ctx, pool,
		"Weekly Quota Boundary",
		"weekly-quota-"+token+"@example.test",
		token[:20],
	)

	pickupID, dropoffID, routeID := insertWeeklyQuotaRouteFixture(t, ctx, pool, token)
	fixture := weeklyQuotaCleanupFixture{
		routeID: routeID, pickupID: pickupID, dropoffID: dropoffID, userID: userID,
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupWeeklyQuotaFixture(t, cleanupCtx, pool, fixture)
	})

	// Karachi week of 2024-01-08: [Mon Jan 8 00:00 PKT, Mon Jan 15 00:00 PKT)
	const karachiWeekMonday = "2024-01-08"
	tripInWeek := mustKarachiTime(t, loc, 2024, 1, 8, 2, 0)
	tripBeforeWeek := mustKarachiTime(t, loc, 2024, 1, 7, 23, 30)
	tripAtWeekEnd := mustKarachiTime(t, loc, 2024, 1, 15, 0, 0)

	tripInWeekID := insertTripWithDeparture(t, ctx, pool, routeID, tripInWeek)
	tripBeforeWeekID := insertTripWithDeparture(t, ctx, pool, routeID, tripBeforeWeek)
	tripAtWeekEndID := insertTripWithDeparture(t, ctx, pool, routeID, tripAtWeekEnd)

	insertConfirmedTicket(t, ctx, pool, tripInWeekID, userID, pickupID, dropoffID, "AA01")
	insertConfirmedTicket(t, ctx, pool, tripBeforeWeekID, userID, pickupID, dropoffID, "BB02")
	insertConfirmedTicket(t, ctx, pool, tripAtWeekEndID, userID, pickupID, dropoffID, "CC03")

	referenceCases := []struct {
		name     string
		at       time.Time
		wantUse  int64
		weekDate string
	}{
		{
			name:     "monday 00:00 PKT",
			at:       mustKarachiTime(t, loc, 2024, 1, 8, 0, 0),
			wantUse:  1,
			weekDate: karachiWeekMonday,
		},
		{
			name:     "monday 02:00 PKT",
			at:       mustKarachiTime(t, loc, 2024, 1, 8, 2, 0),
			wantUse:  1,
			weekDate: karachiWeekMonday,
		},
		{
			name:     "monday 04:59 PKT",
			at:       mustKarachiTime(t, loc, 2024, 1, 8, 4, 59),
			wantUse:  1,
			weekDate: karachiWeekMonday,
		},
		{
			name:     "monday 05:00 PKT",
			at:       mustKarachiTime(t, loc, 2024, 1, 8, 5, 0),
			wantUse:  1,
			weekDate: karachiWeekMonday,
		},
		{
			name:     "sunday 23:00 PKT prior week",
			at:       mustKarachiTime(t, loc, 2024, 1, 7, 23, 0),
			wantUse:  1, // only the Sunday evening trip; Monday 02:00 trip is in the next Karachi week
			weekDate: "2024-01-01",
		},
	}

	for _, tc := range referenceCases {
		t.Run(tc.name, func(t *testing.T) {
			weekStart, weekEnd := svc.quotaWeekBounds(tc.at)
			require.Equal(t, tc.weekDate, weekStart.Format("2006-01-02"))

			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`)
			require.NoError(t, err)

			var sessionTZ string
			err = tx.QueryRow(ctx, `SHOW timezone`).Scan(&sessionTZ)
			require.NoError(t, err)
			require.Equal(t, "UTC", sessionTZ)

			q := transport_db.New(tx)
			count, err := q.GetWeeklyTicketCountByDirection(ctx, transport_db.GetWeeklyTicketCountByDirectionParams{
				UserID:    userID,
				Direction: "OUTBOUND",
				WeekStart: weekStart,
				WeekEnd:   weekEnd,
			})
			require.NoError(t, err)
			require.Equal(t, tc.wantUse, count, "usage count with UTC session should follow Karachi week bounds")
		})
	}

	t.Run("exclusive week end", func(t *testing.T) {
		weekStart, weekEnd := svc.quotaWeekBounds(mustKarachiTime(t, loc, 2024, 1, 8, 2, 0))
		require.Equal(t, tripAtWeekEnd, weekEnd)

		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`)
		require.NoError(t, err)

		q := transport_db.New(tx)
		count, err := q.GetWeeklyTicketCountByDirection(ctx, transport_db.GetWeeklyTicketCountByDirectionParams{
			UserID: userID, Direction: "OUTBOUND", WeekStart: weekStart, WeekEnd: weekEnd,
		})
		require.NoError(t, err)
		// Includes Jan 8 02:00 trip; excludes Jan 15 00:00 (exactly weekEnd) and prior-week Sunday trip.
		require.Equal(t, int64(1), count)
	})
}

func TestQuotaOverrideAlignsWithKarachiWeekUsagePostgreSQL(t *testing.T) {
	pool := openQuotaTestPool(t)
	loc := mustKarachi(t)
	svc := &Service{loc: loc}
	ctx := context.Background()
	token := strings.ReplaceAll(uuid.New().String(), "-", "")
	userID := insertTestUser(t, ctx, pool,
		"Quota Override Align",
		"quota-align-"+token+"@example.test",
		token[4:24],
	)

	pickupID, dropoffID, routeID := insertWeeklyQuotaRouteFixture(t, ctx, pool, token)
	fixture := weeklyQuotaCleanupFixture{
		routeID: routeID, pickupID: pickupID, dropoffID: dropoffID, userID: userID,
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cleanupWeeklyQuotaFixture(t, cleanupCtx, pool, fixture)
	})

	reference := mustKarachiTime(t, loc, 2024, 1, 8, 2, 0)
	weekStart, weekEnd := svc.quotaWeekBounds(reference)
	tripID := insertTripWithDeparture(t, ctx, pool, routeID, reference)
	insertConfirmedTicket(t, ctx, pool, tripID, userID, pickupID, dropoffID, "OV01")

	insertOverride(t, ctx, pool, userID, "OUTBOUND", "2024-01-08", "7 days", 3)

	extra, err := svc.GetQuotaExtraBookings(ctx, pool, userID, "OUTBOUND", reference)
	require.NoError(t, err)
	require.Equal(t, 3, extra)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`)
	require.NoError(t, err)

	q := transport_db.New(tx)
	usage, err := q.GetWeeklyTicketCountByDirection(ctx, transport_db.GetWeeklyTicketCountByDirectionParams{
		UserID:    userID,
		Direction: "OUTBOUND",
		WeekStart: weekStart,
		WeekEnd:   weekEnd,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), usage)

	// Monday 02:00 PKT previously misaligned with UTC date_trunc; override week must match usage week.
	require.Equal(t, "2024-01-08", weekStart.Format("2006-01-02"))
}

func mustKarachiTime(t *testing.T, loc *time.Location, year, month, day, hour, min int) time.Time {
	t.Helper()
	return time.Date(year, time.Month(month), day, hour, min, 0, 0, loc)
}

func insertWeeklyQuotaRouteFixture(t *testing.T, ctx context.Context, db transport_db.DBTX, token string) (pickupID, dropoffID, routeID uuid.UUID) {
	t.Helper()
	err := db.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "pickup "+token).Scan(&pickupID)
	require.NoError(t, err)
	err = db.QueryRow(ctx, `INSERT INTO giki_transport.stops (address) VALUES ($1) RETURNING id`, "dropoff "+token).Scan(&dropoffID)
	require.NoError(t, err)
	err = db.QueryRow(ctx, `
		INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		VALUES ($1, $2, $3) RETURNING id
	`, "route "+token, pickupID, dropoffID).Scan(&routeID)
	require.NoError(t, err)
	return pickupID, dropoffID, routeID
}

func insertTripWithDeparture(t *testing.T, ctx context.Context, db transport_db.DBTX, routeID uuid.UUID, departure time.Time) uuid.UUID {
	t.Helper()
	var tripID uuid.UUID
	err := db.QueryRow(ctx, `
		INSERT INTO giki_transport.trip (
			route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes,
			direction, bus_type, total_capacity, available_seats, manual_status
		) VALUES ($1, $2, 0, 0, 'OUTBOUND', 'STUDENT', 50, 50, 'OPEN')
		RETURNING id
	`, routeID, departure).Scan(&tripID)
	require.NoError(t, err)
	return tripID
}

func insertConfirmedTicket(t *testing.T, ctx context.Context, db transport_db.DBTX, tripID, userID, pickupID, dropoffID uuid.UUID, code string) {
	t.Helper()
	var serial int
	err := db.QueryRow(ctx, `SELECT COALESCE(MAX(serial_no), 0) + 1 FROM giki_transport.tickets WHERE trip_id = $1`, tripID).Scan(&serial)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `
		INSERT INTO giki_transport.tickets (
			trip_id, user_id, serial_no, ticket_code, pickup_stop_id, dropoff_stop_id,
			passenger_name, passenger_relation, status
		) VALUES ($1, $2, $3, $4, $5, $6, 'Test', 'SELF', 'CONFIRMED')
	`, tripID, userID, serial, code, pickupID, dropoffID)
	require.NoError(t, err)
}

func cleanupWeeklyQuotaFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture weeklyQuotaCleanupFixture) {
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

	exec(`DELETE FROM giki_transport.user_quota_overrides WHERE user_id = $1`, fixture.userID)
	exec(`DELETE FROM giki_transport.tickets WHERE user_id = $1`, fixture.userID)
	exec(`DELETE FROM giki_transport.trip_holds WHERE user_id = $1`, fixture.userID)
	exec(`DELETE FROM giki_transport.trip WHERE route_id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.routes WHERE id = $1`, fixture.routeID)
	exec(`DELETE FROM giki_transport.stops WHERE id = $1`, fixture.pickupID)
	exec(`DELETE FROM giki_transport.stops WHERE id = $1`, fixture.dropoffID)
	exec(`DELETE FROM giki_wallet.users WHERE id = $1`, fixture.userID)
	require.NoError(t, tx.Commit(ctx))
}

func TestQuotaWeekBoundsUnit(t *testing.T) {
	loc := mustKarachi(t)
	svc := &Service{loc: loc}

	tests := []struct {
		name          string
		at            time.Time
		wantStartDate string
		wantEndDate   string
	}{
		{
			name:          "monday 00:00 PKT",
			at:            time.Date(2024, 1, 8, 0, 0, 0, 0, loc),
			wantStartDate: "2024-01-08",
			wantEndDate:   "2024-01-15",
		},
		{
			name:          "monday 02:00 PKT",
			at:            time.Date(2024, 1, 8, 2, 0, 0, 0, loc),
			wantStartDate: "2024-01-08",
			wantEndDate:   "2024-01-15",
		},
		{
			name:          "monday 04:59 PKT",
			at:            time.Date(2024, 1, 8, 4, 59, 0, 0, loc),
			wantStartDate: "2024-01-08",
			wantEndDate:   "2024-01-15",
		},
		{
			name:          "monday 05:00 PKT",
			at:            time.Date(2024, 1, 8, 5, 0, 0, 0, loc),
			wantStartDate: "2024-01-08",
			wantEndDate:   "2024-01-15",
		},
		{
			name:          "sunday 23:00 PKT",
			at:            time.Date(2024, 1, 7, 23, 0, 0, 0, loc),
			wantStartDate: "2024-01-01",
			wantEndDate:   "2024-01-08",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end := svc.quotaWeekBounds(tt.at)
			require.Equal(t, tt.wantStartDate, start.Format("2006-01-02"))
			require.Equal(t, tt.wantEndDate, end.Format("2006-01-02"))
			require.Equal(t, 7*24*time.Hour, end.Sub(start))
		})
	}
}
