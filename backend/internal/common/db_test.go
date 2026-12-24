package common

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// openSingleConnPool returns a one-connection pool, so any leaked connection blocks the next use.
func openSingleConnPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(ctx))
	return pool
}

func holdOnlyConnection(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	require.NoError(t, err)
	t.Cleanup(conn.Release)
}

func requireAppCode(t *testing.T, err error, want *commonerrors.AppError) {
	t.Helper()
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, want.Code, appErr.Code)
	require.Equal(t, want.StatusCode, appErr.StatusCode)
}

// requirePoolUsable proves the only connection came back clean and outside any transaction.
func requirePoolUsable(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	// pgx destroys an interrupted connection in the background.
	require.Eventually(t, func() bool { return pool.Stat().AcquiredConns() == 0 }, 5*time.Second, 10*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	require.Equal(t, byte('I'), conn.Conn().PgConn().TxStatus())
	var one int
	require.NoError(t, conn.QueryRow(ctx, `SELECT 1`).Scan(&one))
}

func createScratchTable(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `CREATE TABLE IF NOT EXISTS public.with_transaction_test (id int)`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `DROP TABLE IF EXISTS public.with_transaction_test`)
		require.NoError(t, err)
	})
}

func countScratchRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM public.with_transaction_test`).Scan(&n))
	return n
}

func TestWithTransactionFullPoolReturnsPoolTimeoutAfterFiveSeconds(t *testing.T) {
	pool := openSingleConnPool(t)
	holdOnlyConnection(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	err := WithTransaction(ctx, pool, func(pgx.Tx) error {
		t.Error("callback ran without a connection")
		return nil
	})
	elapsed := time.Since(start)

	requireAppCode(t, err, commonerrors.ErrDBPoolTimeout)
	require.NoError(t, ctx.Err(), "the request itself must still be live")
	require.GreaterOrEqual(t, elapsed, 4900*time.Millisecond)
	require.Less(t, elapsed, 8*time.Second)
}

func TestWithTransactionEarlierCallerDeadlineWins(t *testing.T) {
	pool := openSingleConnPool(t)
	holdOnlyConnection(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := WithTransaction(ctx, pool, func(pgx.Tx) error { return nil })

	requireAppCode(t, err, commonerrors.ErrRequestTimeout)
	require.Less(t, time.Since(start), 3*time.Second)
}

func TestWithTransactionCancelledCallerIsNotATimeout(t *testing.T) {
	pool := openSingleConnPool(t)
	holdOnlyConnection(t, pool)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	err := WithTransaction(ctx, pool, func(pgx.Tx) error { return nil })

	requireAppCode(t, err, commonerrors.ErrTransactionBegin)
	require.ErrorIs(t, err, context.Canceled)
}

func TestWithTransactionWorkMayOutlastTheAcquireCap(t *testing.T) {
	pool := openSingleConnPool(t)
	createScratchTable(t, pool)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_sleep(5.5)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO public.with_transaction_test VALUES (1)`)
		return err
	})

	require.NoError(t, err)
	require.Equal(t, 1, countScratchRows(t, pool))
	requirePoolUsable(t, pool)
}

func TestWithTransactionRollsBackAfterCallerDeadlineExpires(t *testing.T) {
	pool := openSingleConnPool(t)
	createScratchTable(t, pool)

	// The callback fails while the connection is idle, so only a rollback on a
	// separate context can end the transaction and keep the connection.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	connsBefore := pool.Stat().NewConnsCount()
	err := WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO public.with_transaction_test VALUES (1)`); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	requirePoolUsable(t, pool)
	require.Equal(t, connsBefore, pool.Stat().NewConnsCount(), "a clean rollback keeps the connection")
	require.Zero(t, countScratchRows(t, pool))
}

func TestWithTransactionDiscardsConnectionInterruptedMidQuery(t *testing.T) {
	pool := openSingleConnPool(t)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT pg_sleep(10)`)
		return err
	})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	requirePoolUsable(t, pool)
}

func TestWithTransactionFailuresReleaseTheOnlyConnection(t *testing.T) {
	pool := openSingleConnPool(t)
	createScratchTable(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	errCallback := errors.New("callback failed")
	err := WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		_, execErr := tx.Exec(ctx, `INSERT INTO public.with_transaction_test VALUES (1)`)
		require.NoError(t, execErr)
		return errCallback
	})
	require.ErrorIs(t, err, errCallback)
	requirePoolUsable(t, pool)

	// An aborted transaction cannot commit, even if the callback hides the error.
	err = WithTransaction(ctx, pool, func(tx pgx.Tx) error {
		_, execErr := tx.Exec(ctx, `SELECT 1/0`)
		require.Error(t, execErr)
		return nil
	})
	requireAppCode(t, err, commonerrors.ErrTransactionCommit)
	requirePoolUsable(t, pool)

	require.Panics(t, func() {
		_ = WithTransaction(ctx, pool, func(pgx.Tx) error { panic("boom") })
	})
	requirePoolUsable(t, pool)
	require.Zero(t, countScratchRows(t, pool))
}
