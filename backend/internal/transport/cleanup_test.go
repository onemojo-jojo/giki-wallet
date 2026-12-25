package transport

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Stops the worker while it waits for a locked table, so shutdown never closes a pool in use.
func TestCleanupWorkerStopsDuringARun(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	background := context.Background()
	pool, err := pgxpool.New(background, databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	lock, err := pool.Begin(background)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback(background) }()
	_, err = lock.Exec(background, `LOCK TABLE giki_transport.trip_holds IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)

	ctx, stop := context.WithCancel(background)
	defer stop()
	done := StartCleanupWorker(ctx, pool, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		var waiting bool
		err := pool.QueryRow(background, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE relation = 'giki_transport.trip_holds'::regclass AND NOT granted)`).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond)
	select {
	case <-done:
		t.Fatal("stopped before its context ended")
	default:
	}

	stop()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("still running after its context ended")
	}
}
