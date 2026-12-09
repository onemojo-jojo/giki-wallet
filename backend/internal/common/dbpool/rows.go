package dbpool

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Row lifecycle mirrors github.com/jackc/pgx/v5/pgxpool v5.8.0 so connections are
// not released until rows are closed or Scan completes.

type errRows struct {
	err error
}

func (errRows) Close()                                       {}
func (e errRows) Err() error                                 { return e.err }
func (errRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (errRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (errRows) Next() bool                                   { return false }
func (e errRows) Scan(dest ...any) error                     { return e.err }
func (e errRows) Values() ([]any, error)                     { return nil, e.err }
func (e errRows) RawValues() [][]byte                        { return nil }
func (e errRows) Conn() *pgx.Conn                            { return nil }

type errRow struct {
	err error
}

func (e errRow) Scan(dest ...any) error { return e.err }

type cappedRows struct {
	ctx context.Context
	r   pgx.Rows
	c   *pgxpool.Conn
	err error
}

func (rows *cappedRows) Close() {
	if rows.r != nil {
		rows.r.Close()
	}
	if rows.c != nil {
		rows.c.Release()
		rows.c = nil
	}
}

func (rows *cappedRows) Err() error {
	if rows.err != nil {
		return rows.err
	}
	return ClassifyExecutionError(rows.ctx, rows.r.Err())
}

func (rows *cappedRows) CommandTag() pgconn.CommandTag {
	return rows.r.CommandTag()
}

func (rows *cappedRows) FieldDescriptions() []pgconn.FieldDescription {
	return rows.r.FieldDescriptions()
}

func (rows *cappedRows) Next() bool {
	if rows.err != nil {
		return false
	}

	n := rows.r.Next()
	if !n {
		rows.Close()
	}
	return n
}

func (rows *cappedRows) Scan(dest ...any) error {
	err := rows.r.Scan(dest...)
	if err != nil {
		err = ClassifyExecutionError(rows.ctx, err)
		rows.Close()
	}
	return err
}

func (rows *cappedRows) Values() ([]any, error) {
	values, err := rows.r.Values()
	if err != nil {
		err = ClassifyExecutionError(rows.ctx, err)
		rows.Close()
	}
	return values, err
}

func (rows *cappedRows) RawValues() [][]byte {
	return rows.r.RawValues()
}

func (rows *cappedRows) Conn() *pgx.Conn {
	return rows.r.Conn()
}

type cappedRow struct {
	ctx context.Context
	r   pgx.Row
	c   *pgxpool.Conn
	err error
}

func (row *cappedRow) Scan(dest ...any) error {
	if row.err != nil {
		return row.err
	}

	panicked := true
	defer func() {
		if panicked && row.c != nil {
			row.c.Release()
		}
	}()
	err := row.r.Scan(dest...)
	panicked = false
	if row.c != nil {
		row.c.Release()
		row.c = nil
	}
	return ClassifyExecutionError(row.ctx, err)
}
