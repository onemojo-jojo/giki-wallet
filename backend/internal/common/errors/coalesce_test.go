package errors_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/common/dbpool"
)

func TestResolveForResponsePrefersInnerDBPoolTimeout(t *testing.T) {
	inner := dbpool.ErrDBPoolTimeout
	wrapped := commonerrors.Wrap(commonerrors.ErrDatabase, inner)

	got, ok := commonerrors.ResolveForResponse(wrapped)
	if !ok || got.Code != "DB_POOL_TIMEOUT" || got.StatusCode != 503 {
		t.Fatalf("got ok=%v code=%s status=%d", ok, got.Code, got.StatusCode)
	}
}

func TestResolveForResponsePrefersInnerRequestTimeout(t *testing.T) {
	inner := dbpool.ErrRequestTimeout
	wrapped := commonerrors.Wrap(commonerrors.ErrDatabase, inner)

	got, ok := commonerrors.ResolveForResponse(wrapped)
	if !ok || got.Code != "REQUEST_TIMEOUT" || got.StatusCode != 504 {
		t.Fatalf("got ok=%v code=%s status=%d", ok, got.Code, got.StatusCode)
	}
}

func TestResolveForResponseWrappedDeadlineExceeded(t *testing.T) {
	wrapped := commonerrors.Wrap(commonerrors.ErrDatabase, context.DeadlineExceeded)

	got, ok := commonerrors.ResolveForResponse(wrapped)
	if !ok || got.Code != "REQUEST_TIMEOUT" || got.StatusCode != 504 {
		t.Fatalf("got ok=%v code=%s status=%d", ok, got.Code, got.StatusCode)
	}
}

func TestResolveForResponseDoesNotMapCanceled(t *testing.T) {
	_, ok := commonerrors.ResolveForResponse(context.Canceled)
	if ok {
		t.Fatal("expected false for canceled context")
	}
}

func TestResolveForResponseKeepsOrdinaryDatabaseError(t *testing.T) {
	wrapped := commonerrors.Wrap(commonerrors.ErrDatabase, errors.New("relation missing"))

	got, ok := commonerrors.ResolveForResponse(wrapped)
	if !ok || got.Code != commonerrors.ErrDatabase.Code || got.StatusCode != http.StatusInternalServerError {
		t.Fatalf("got ok=%v code=%s", ok, got.Code)
	}
}