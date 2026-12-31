package transport

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openSingleConnTransportPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	return openConfiguredPool(t, databaseURL, 1, "transaction-helper-"+uuid.NewString()[:8])
}

func TestCleanupSingleHoldReturnsSeatOnce(t *testing.T) {
	pool := openSingleConnTransportPool(t)
	ctx := context.Background()
	fixture := seedTripStatusFixture(t, ctx, pool, 48*time.Hour, 10000, 60)
	t.Cleanup(func() { cleanupTripStatusFixture(t, ctx, pool, fixture) })

	var holdID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_transport.trip_holds (trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at)
		VALUES ($1, $2, $3, $4, NOW() - INTERVAL '1 minute') RETURNING id
	`, fixture.tripID, fixture.userID, fixture.pickupStopID, fixture.dropoffStopID).Scan(&holdID))
	_, err := pool.Exec(ctx, `UPDATE giki_transport.trip SET available_seats = 49 WHERE id = $1`, fixture.tripID)
	require.NoError(t, err)

	q := transport_db.New(pool)
	for range 2 { // the second pass finds no hold and must not add another seat
		require.NoError(t, cleanupSingleHold(ctx, pool, q, holdID, fixture.tripID))
		var seats, holds int
		require.NoError(t, pool.QueryRow(ctx, `SELECT available_seats FROM giki_transport.trip WHERE id = $1`, fixture.tripID).Scan(&seats))
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM giki_transport.trip_holds WHERE id = $1`, holdID).Scan(&holds))
		require.Equal(t, 50, seats)
		require.Zero(t, holds)
	}
	require.Zero(t, pool.Stat().AcquiredConns())
}

func TestSetQuotaOverridesIsAllOrNothing(t *testing.T) {
	pool := openSingleConnTransportPool(t)
	ctx := context.Background()
	loc := mustKarachi(t)
	token := uuid.NewString()
	userID := insertTestUser(t, ctx, pool, "Quota Override", "quota-override-"+token+"@example.test", token[:20])
	t.Cleanup(func() {
		_, err := pool.Exec(ctx, `DELETE FROM giki_transport.user_quota_overrides WHERE user_id = $1`, userID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.users WHERE id = $1`, userID)
		require.NoError(t, err)
	})

	now := time.Now().In(loc)
	monday := time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7, 0, 0, 0, 0, loc)
	req := QuotaOverrideRequest{
		UserIDs: []uuid.UUID{userID, uuid.New()}, Direction: "OUTBOUND", WeekStart: monday.Format("2006-01-02"),
		ExpiresAt: monday.AddDate(0, 0, 7), ExtraBookings: 1, Reason: "integration test",
	}
	service := NewService(pool, nil, nil, loc)
	count := func() (n int) {
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM giki_transport.user_quota_overrides WHERE user_id = $1`, userID).Scan(&n))
		return n
	}

	_, err := service.SetQuotaOverrides(ctx, userID, req)
	require.ErrorContains(t, err, "all user_ids must belong to active student accounts")
	require.Zero(t, count(), "one unknown user must roll back the whole request")

	req.UserIDs = []uuid.UUID{userID}
	affected, err := service.SetQuotaOverrides(ctx, userID, req)
	require.NoError(t, err)
	require.Equal(t, 1, affected)
	require.Equal(t, 1, count())
}
