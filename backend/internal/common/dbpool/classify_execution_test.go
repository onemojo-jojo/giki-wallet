package dbpool

import (
	"context"
	"errors"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

func TestClassifyExecutionErrorParentDeadline(t *testing.T) {
	parent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	err := ClassifyExecutionError(parent, context.DeadlineExceeded)
	var appErr *commonerrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError, got %v", err)
	}
	if appErr.Code != ErrRequestTimeout.Code || appErr.StatusCode != 504 {
		t.Fatalf("got code=%s status=%d", appErr.Code, appErr.StatusCode)
	}
}

func TestClassifyExecutionErrorPropagatesCanceled(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()

	err := ClassifyExecutionError(parent, context.Canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancel propagation, got %v", err)
	}
	var appErr *commonerrors.AppError
	if errors.As(err, &appErr) {
		t.Fatalf("did not expect AppError, got %v", appErr)
	}
}

func TestClassifyExecutionErrorLeavesDatabaseError(t *testing.T) {
	parent := context.Background()
	raw := errors.New("syntax error at position 1")
	err := ClassifyExecutionError(parent, raw)
	if !errors.Is(err, raw) {
		t.Fatalf("expected unchanged error, got %v", err)
	}
}