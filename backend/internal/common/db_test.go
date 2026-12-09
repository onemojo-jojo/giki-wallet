package common

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/common/dbpool"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func openDBTestPool(t *testing.T) *dbpool.CappedPool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return dbpool.NewCapped(pool, dbpool.DefaultAcquireTimeout)
}

func TestWithTransactionCommitsWithParentContext(t *testing.T) {
	capped := openDBTestPool(t)
	raw := capped.Underlying()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := WithTransaction(ctx, capped, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT 1`)
		return err
	})
	require.NoError(t, err)
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}

func TestWithTransactionRollbackReleasesAfterFnError(t *testing.T) {
	capped := openDBTestPool(t)
	raw := capped.Underlying()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := WithTransaction(ctx, capped, func(tx pgx.Tx) error {
		require.Equal(t, int32(1), raw.Stat().AcquiredConns())
		return commonerrors.ErrInternal
	})
	require.Error(t, err)
	require.Equal(t, int32(0), raw.Stat().AcquiredConns())
}

func TestWithTransactionPropagatesDBPoolTimeout(t *testing.T) {
	rawURL := os.Getenv("TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(rawURL)
	require.NoError(t, err)
	cfg.MaxConns = 1
	raw, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(raw.Close)

	capped := dbpool.NewCapped(raw, 200*time.Millisecond)

	holdCtx, holdCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer holdCancel()
	conn, err := raw.Acquire(holdCtx)
	require.NoError(t, err)
	defer conn.Release()

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()

	err = WithTransaction(waitCtx, capped, func(tx pgx.Tx) error {
		return nil
	})
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.True(t, errors.As(err, &appErr))
	require.Equal(t, dbpool.ErrDBPoolTimeout.Code, appErr.Code)
	require.Equal(t, int32(1), raw.Stat().AcquiredConns(), "failed Begin must not add a checkout beyond the intentional hold")

	conn.Release()
	requireDBAcquiredConnsEventually(t, raw, 0, 2*time.Second)
}

func requireDBAcquiredConnsEventually(t *testing.T, pool *pgxpool.Pool, want int32, wait time.Duration) {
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
