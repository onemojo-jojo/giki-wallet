package common

import (
	"context"
	std_errors "errors"
	"log"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// transactionAcquireTimeout caps only the wait for a pool connection.
	transactionAcquireTimeout = 5 * time.Second
	// transactionRollbackTimeout bounds cleanup, which must run even after ctx has expired.
	transactionRollbackTimeout = 5 * time.Second
)

type TransactionFunc func(pgx.Tx) error

// WithTransaction runs fn in a transaction. Waiting for a connection is capped at
// transactionAcquireTimeout (or ctx's deadline, if earlier). BEGIN, fn and COMMIT
// run on ctx, so the cap never cuts short work that already has a connection.
func WithTransaction(ctx context.Context, pool *pgxpool.Pool, fn TransactionFunc) error {
	conn, err := acquireForTransaction(ctx, pool)
	if err != nil {
		return err
	}
	// Release destroys the connection if it is closed or still inside a transaction,
	// so a failed rollback cannot put a dirty connection back in the pool.
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return transactionStartError(ctx, err)
	}
	defer rollbackTransaction(ctx, tx)

	if txErr := fn(tx); txErr != nil {
		return txErr
	}

	if commitErr := tx.Commit(ctx); commitErr != nil {
		return commonerrors.Wrap(commonerrors.ErrTransactionCommit, commitErr)
	}

	return nil
}

func acquireForTransaction(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	acquireCtx, cancel := context.WithTimeout(ctx, transactionAcquireTimeout)
	defer cancel()

	conn, err := pool.Acquire(acquireCtx)
	if err == nil {
		return conn, nil
	}
	if ctx.Err() == nil && std_errors.Is(acquireCtx.Err(), context.DeadlineExceeded) {
		return nil, commonerrors.Wrap(commonerrors.ErrDBPoolTimeout, err)
	}
	return nil, transactionStartError(ctx, err)
}

// transactionStartError reports the caller's own expired deadline as a request timeout.
// Cancellation and every other failure stay ErrTransactionBegin.
func transactionStartError(ctx context.Context, err error) error {
	if std_errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return commonerrors.Wrap(commonerrors.ErrRequestTimeout, err)
	}
	return commonerrors.Wrap(commonerrors.ErrTransactionBegin, err)
}

func rollbackTransaction(ctx context.Context, tx pgx.Tx) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), transactionRollbackTimeout)
	defer cancel()

	if err := tx.Rollback(cleanupCtx); err != nil && !std_errors.Is(err, pgx.ErrTxClosed) {
		log.Printf("ERROR: transaction rollback failed, connection will be discarded: %v", err)
	}
}
