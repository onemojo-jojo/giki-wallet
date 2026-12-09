package dbpool

import (
	"context"
	"errors"
	"testing"
	"time"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

func TestContextForAcquireRespectsShorterParentDeadline(t *testing.T) {
	parent, parentCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer parentCancel()

	child, cancel := ContextForAcquire(parent, 5*time.Second)
	defer cancel()

	parentDeadline, ok := parent.Deadline()
	if !ok {
		t.Fatal("expected parent deadline")
	}
	childDeadline, ok := child.Deadline()
	if !ok {
		t.Fatal("expected child deadline")
	}
	if childDeadline.After(parentDeadline) {
		t.Fatalf("child deadline %v should not be after parent %v", childDeadline, parentDeadline)
	}
}

func TestClassifyAcquireErrorParentDeadline(t *testing.T) {
	parent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if !errors.Is(parent.Err(), context.DeadlineExceeded) {
		t.Fatalf("parent context should be expired, got %v", parent.Err())
	}

	err := ClassifyAcquireError(parent, context.DeadlineExceeded)
	var appErr *commonerrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError, got %v", err)
	}
	if appErr.Code != ErrRequestTimeout.Code || appErr.StatusCode != 504 {
		t.Fatalf("got code=%s status=%d", appErr.Code, appErr.StatusCode)
	}
}

func TestClassifyAcquireErrorPoolCap(t *testing.T) {
	parent := context.Background()
	err := ClassifyAcquireError(parent, context.DeadlineExceeded)
	var appErr *commonerrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError, got %v", err)
	}
	if appErr.Code != ErrDBPoolTimeout.Code || appErr.StatusCode != 503 {
		t.Fatalf("got code=%s status=%d", appErr.Code, appErr.StatusCode)
	}
}

func TestParentRequestDeadlineExpiredByTimestamp(t *testing.T) {
	deadline := time.Now().Add(-10 * time.Millisecond)
	parent, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	if !parentRequestDeadlineExpired(parent) {
		t.Fatal("expected parent to be expired by deadline timestamp")
	}

	err := ClassifyAcquireError(parent, context.DeadlineExceeded)
	var appErr *commonerrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError, got %v", err)
	}
	if appErr.Code != ErrRequestTimeout.Code {
		t.Fatalf("code=%s want %s", appErr.Code, ErrRequestTimeout.Code)
	}
}

func TestParentRequestDeadlineExpiredWhileParentStillValid(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	if parentRequestDeadlineExpired(parent) {
		t.Fatal("expected parent request deadline to still be valid")
	}

	err := ClassifyAcquireError(parent, context.DeadlineExceeded)
	var appErr *commonerrors.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected AppError, got %v", err)
	}
	if appErr.Code != ErrDBPoolTimeout.Code {
		t.Fatalf("code=%s want %s", appErr.Code, ErrDBPoolTimeout.Code)
	}
}

func TestClassifyAcquireErrorPropagatesParentCanceled(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()

	err := ClassifyAcquireError(parent, context.Canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled propagation, got %v", err)
	}
	var appErr *commonerrors.AppError
	if errors.As(err, &appErr) {
		t.Fatalf("did not expect AppError remapping for parent cancel, got %v", appErr)
	}
}
