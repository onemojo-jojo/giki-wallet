package dbpool

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openTestPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	cfg, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	cfg.MaxConns = maxConns
	cfg.MinConns = 0

	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))
	return pool
}

func requireAcquiredConnsEventually(t *testing.T, pool *pgxpool.Pool, want int32, wait time.Duration) {
	t.Helper()
	deadline := time.Now().Add(wait)
	var last int32
	for time.Now().Before(deadline) {
		last = pool.Stat().AcquiredConns()
		if last == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("AcquiredConns()=%d want %d within %s", last, want, wait)
}

func TestCappedPoolQueryReleasesOnClose(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rows, err := capped.Query(ctx, `SELECT 1`)
	require.NoError(t, err)
	require.Equal(t, int32(1), raw.Stat().AcquiredConns())

	require.True(t, rows.Next())
	var n int
	require.NoError(t, rows.Scan(&n))
	require.Equal(t, 1, n)
	rows.Close()
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}

func TestCappedPoolQueryRowReleasesOnScan(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var n int
	err := capped.QueryRow(ctx, `SELECT 1`).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}

func TestCappedPoolExecReleasesOnReturn(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := capped.Exec(ctx, `SELECT 1`)
	require.NoError(t, err)
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}

func TestCappedPoolBeginReleasesOnRollback(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tx, err := capped.Begin(ctx)
	require.NoError(t, err)
	require.Equal(t, int32(1), raw.Stat().AcquiredConns())

	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cleanupCancel()
	require.NoError(t, tx.Rollback(cleanupCtx))
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}

func TestCappedPoolAcquireTimeoutClassified(t *testing.T) {
	raw := openTestPool(t, 1)
	capped := NewCapped(raw, 200*time.Millisecond)

	holdCtx, holdCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer holdCancel()

	conn, err := raw.Acquire(holdCtx)
	require.NoError(t, err)
	defer conn.Release()

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer waitCancel()

	_, err = capped.Query(waitCtx, `SELECT 1`)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.True(t, errors.As(err, &appErr))
	require.Equal(t, ErrDBPoolTimeout.Code, appErr.Code)
	require.Equal(t, int32(1), raw.Stat().AcquiredConns(), "only the intentional pool hold should remain checked out")

	conn.Release()
	requireAcquiredConnsEventually(t, raw, 0, 2*time.Second)
}

func TestCappedPoolRequestDeadlineClassified(t *testing.T) {
	raw := openTestPool(t, 1)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	holdCtx, holdCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer holdCancel()
	conn, err := raw.Acquire(holdCtx)
	require.NoError(t, err)
	defer conn.Release()

	parent, parentCancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer parentCancel()

	var wg sync.WaitGroup
	wg.Add(1)
	var got error
	go func() {
		defer wg.Done()
		_, got = capped.Query(parent, `SELECT 1`)
	}()

	wg.Wait()
	require.Error(t, got)
	var appErr *commonerrors.AppError
	require.True(t, errors.As(got, &appErr))
	require.Equal(t, ErrRequestTimeout.Code, appErr.Code)
}

func TestCappedPoolExecClassifiesExecutionDeadline(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	_, err := capped.Exec(ctx, `SELECT pg_sleep(5)`)
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.True(t, errors.As(err, &appErr))
	require.Equal(t, ErrRequestTimeout.Code, appErr.Code)
	requireAcquiredConnsEventually(t, raw, 0, 2*time.Second)
}

func TestCappedPoolQueryClassifiesExecutionDeadline(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	rows, err := capped.Query(ctx, `SELECT pg_sleep(5)`)
	if rows != nil {
		defer rows.Close()
	}
	require.NoError(t, err)

	rows.Next()
	execErr := rows.Err()
	require.Error(t, execErr)
	var appErr *commonerrors.AppError
	require.True(t, errors.As(execErr, &appErr))
	require.Equal(t, ErrRequestTimeout.Code, appErr.Code)
	requireAcquiredConnsEventually(t, raw, 0, 2*time.Second)
}

func TestCappedPoolQueryErrorStillReleases(t *testing.T) {
	raw := openTestPool(t, 2)
	capped := NewCapped(raw, DefaultAcquireTimeout)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := capped.Query(ctx, `SELECT * FROM definitely_missing_table_39`)
	require.Error(t, err)
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}
