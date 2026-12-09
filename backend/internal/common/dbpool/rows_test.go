package dbpool

import (
	"context"
	"errors"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeRow struct {
	err error
}

func (f fakeRow) Scan(dest ...any) error {
	return f.err
}

func TestCappedRowScanClassifiesExecutionDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	row := &cappedRow{ctx: ctx, r: fakeRow{err: context.DeadlineExceeded}}
	err := row.Scan(new(int))
	requireAppErrorCode(t, err, ErrRequestTimeout.Code)
}

func TestCappedRowsScanClassifiesExecutionDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	rows := &cappedRows{
		ctx: ctx,
		r:   &fakeRows{scanErr: context.DeadlineExceeded},
	}
	err := rows.Scan(new(int))
	requireAppErrorCode(t, err, ErrRequestTimeout.Code)
}

type fakeRows struct {
	scanErr error
	closed  bool
}

func (f *fakeRows) Close()                                       { f.closed = true }
func (f *fakeRows) Err() error                                   { return nil }
func (f *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (f *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (f *fakeRows) Next() bool                                   { return true }
func (f *fakeRows) Scan(dest ...any) error                       { return f.scanErr }
func (f *fakeRows) Values() ([]any, error)                       { return nil, f.scanErr }
func (f *fakeRows) RawValues() [][]byte                          { return nil }
func (f *fakeRows) Conn() *pgx.Conn                              { return nil }

func requireAppErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var appErr *commonerrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError, got %v", err)
	}
	if appErr.Code != code {
		t.Fatalf("code=%s want %s", appErr.Code, code)
	}
}