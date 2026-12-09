package common

import (
	"context"
	std_errors "errors"
	"time"

	"github.com/hash-walker/giki-wallet/internal/common/dbpool"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
)

const transactionRollbackTimeout = 5 * time.Second

type TransactionFunc func(pgx.Tx) error

// PoolBeginner begins a transaction on the underlying pool.
type PoolBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func WithTransaction(ctx context.Context, pool PoolBeginner, fn TransactionFunc) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return mapBeginError(err)
	}

	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), transactionRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(cleanupCtx)
	}()

	if txErr := fn(tx); txErr != nil {
		return txErr
	}

	if commitErr := tx.Commit(ctx); commitErr != nil {
		return commonerrors.Wrap(commonerrors.ErrTransactionCommit, commitErr)
	}

	return nil
}

func mapBeginError(err error) error {
	var appErr *commonerrors.AppError
	if std_errors.As(err, &appErr) {
		return err
	}
	return commonerrors.Wrap(commonerrors.ErrTransactionBegin, err)
}

// Ensure CappedPool implements PoolBeginner.
var _ PoolBeginner = (*dbpool.CappedPool)(nil)
