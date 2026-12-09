package dbpool

import (
	"context"
	std_errors "errors"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CappedPool wraps a pgxpool.Pool with a bounded wait when acquiring connections.
// Query execution uses the parent context; acquisition uses a capped context.
type CappedPool struct {
	pool       *pgxpool.Pool
	maxAcquire time.Duration
}

// NewCapped creates a pool wrapper sharing the same underlying pgxpool statistics.
func NewCapped(pool *pgxpool.Pool, maxAcquire time.Duration) *CappedPool {
	if maxAcquire <= 0 {
		maxAcquire = DefaultAcquireTimeout
	}
	return &CappedPool{pool: pool, maxAcquire: maxAcquire}
}

// Underlying returns the raw pool (metrics, intentional Background acquires).
func (p *CappedPool) Underlying() *pgxpool.Pool {
	return p.pool
}

func (p *CappedPool) acquire(parent context.Context) (*pgxpool.Conn, error) {
	acqCtx, cancel := ContextForAcquire(parent, p.maxAcquire)
	defer cancel()

	conn, err := p.pool.Acquire(acqCtx)
	if err != nil {
		return nil, ClassifyAcquireError(parent, err)
	}
	return conn, nil
}

// Exec implements sqlc DBTX.
func (p *CappedPool) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	conn, err := p.acquire(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer conn.Release()

	tag, execErr := conn.Exec(ctx, sql, arguments...)
	return tag, ClassifyExecutionError(ctx, execErr)
}

// Query implements sqlc DBTX.
func (p *CappedPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	conn, err := p.acquire(ctx)
	if err != nil {
		return errRows{err: err}, err
	}

	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		conn.Release()
		classified := ClassifyExecutionError(ctx, err)
		return errRows{err: classified}, classified
	}

	return &cappedRows{ctx: ctx, r: rows, c: conn}, nil
}

// QueryRow implements sqlc DBTX.
func (p *CappedPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	conn, err := p.acquire(ctx)
	if err != nil {
		return errRow{err: err}
	}

	row := conn.QueryRow(ctx, sql, args...)
	return &cappedRow{ctx: ctx, r: row, c: conn}
}

// Begin acquires a connection and opens a transaction (begin phase only).
func (p *CappedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx acquires a connection and opens a transaction.
func (p *CappedPool) BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error) {
	acqCtx, cancel := ContextForAcquire(ctx, p.maxAcquire)
	defer cancel()

	tx, err := p.pool.BeginTx(acqCtx, txOptions)
	if err != nil {
		return nil, classifyBeginError(ctx, err)
	}
	return tx, nil
}

func classifyBeginError(parent context.Context, err error) error {
	if std_errors.Is(err, context.Canceled) && !std_errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if classified := ClassifyAcquireError(parent, err); classified != err {
		return classified
	}
	return commonerrors.Wrap(commonerrors.ErrTransactionBegin, err)
}
