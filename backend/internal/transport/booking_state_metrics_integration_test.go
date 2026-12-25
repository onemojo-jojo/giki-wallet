package transport

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Reads inside a transaction that is rolled back and compares with the values before it.
func TestBookingStateFromDatabase(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()
	fixture := seedConfirmBatchFixture(t, ctx, pool, strings.ReplaceAll(uuid.NewString(), "-", "")[:16], 2)
	t.Cleanup(func() { cleanupConfirmBatchFixture(t, pool, fixture) })

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := tx.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	read := func() bookingState {
		t.Helper()
		state, err := readBookingState(ctx, tx)
		require.NoError(t, err)
		return state
	}
	setSeats := func(n int) {
		t.Helper()
		exec(`UPDATE giki_transport.trip SET available_seats = $2 WHERE id = $1`, fixture.tripID, n)
	}
	exec(`DELETE FROM giki_transport.trip_holds WHERE trip_id <> $1`, fixture.tripID)

	// 100 seats and two holds, so 98 is right.
	setSeats(98)
	base := read()
	require.Zero(t, base.expiredHolds)
	require.Zero(t, base.oldestExpiredAge)
	setSeats(99)
	require.Equal(t, base.tooManyFree+1, read().tooManyFree)
	setSeats(97)
	require.Equal(t, base.tooFewFree+1, read().tooFewFree)

	// Cancelling a trip does not return its seats.
	exec(`UPDATE giki_transport.trip SET manual_status = 'CANCELLED' WHERE id = $1`, fixture.tripID)
	require.Equal(t, base.tooFewFree, read().tooFewFree)

	exec(`UPDATE giki_transport.trip_holds SET expires_at = NOW() - INTERVAL '20 minutes' WHERE id = $1`, fixture.holdIDs[0])
	state := read()
	require.Equal(t, 1.0, state.expiredHolds)
	require.InDelta(t, 1200, state.oldestExpiredAge, 1)
}

// The refresh must be read-only, give up on a locked table and leave the request pool alone.
func TestBookingStateCannotHoldUpBookings(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()
	config := pool.Config().ConnConfig
	require.NoError(t, monitoring.ReadState(ctx, config, refreshBookingState))
	require.Error(t, monitoring.ReadState(ctx, config, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE giki_transport.trip SET available_seats = available_seats`)
		return err
	}))

	lock, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback(ctx) }()
	_, err = lock.Exec(ctx, `LOCK TABLE giki_transport.trip IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	acquired := pool.Stat().AcquireCount()
	start := time.Now()
	require.Error(t, monitoring.ReadState(ctx, config, refreshBookingState))
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, acquired, pool.Stat().AcquireCount())
}
