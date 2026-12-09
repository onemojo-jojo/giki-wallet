package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/common/dbpool"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
)

func TestHandleErrorWrappedRequestTimeout(t *testing.T) {
	err := commonerrors.Wrap(commonerrors.ErrDatabase, dbpool.ErrRequestTimeout)
	rec := httptest.NewRecorder()
	HandleError(rec, err, "req-1")

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status=%d want 504", rec.Code)
	}
	var body common.APIResponse
	if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil {
		t.Fatal(e)
	}
	errObj, ok := body.Error.(map[string]interface{})
	if !ok || errObj["code"] != "REQUEST_TIMEOUT" {
		t.Fatalf("unexpected body: %+v", body.Error)
	}
}

func TestHandleErrorWrappedDBPoolTimeout(t *testing.T) {
	err := commonerrors.Wrap(commonerrors.ErrDatabase, dbpool.ErrDBPoolTimeout)
	rec := httptest.NewRecorder()
	HandleError(rec, err, "req-2")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want 503", rec.Code)
	}
	var body common.APIResponse
	if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil {
		t.Fatal(e)
	}
	errObj, ok := body.Error.(map[string]interface{})
	if !ok || errObj["code"] != "DB_POOL_TIMEOUT" {
		t.Fatalf("unexpected body: %+v", body.Error)
	}
}

func TestHandleErrorCanceledStaysInternal(t *testing.T) {
	rec := httptest.NewRecorder()
	HandleError(rec, context.Canceled, "req-3")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", rec.Code)
	}
}

func TestHandleErrorOrdinaryDatabaseError(t *testing.T) {
	err := commonerrors.Wrap(commonerrors.ErrDatabase, errors.New("relation missing"))
	rec := httptest.NewRecorder()
	HandleError(rec, err, "req-4")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d want 500", rec.Code)
	}
	var body common.APIResponse
	if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil {
		t.Fatal(e)
	}
	errObj, ok := body.Error.(map[string]interface{})
	if !ok || errObj["code"] != "DATABASE_ERROR" {
		t.Fatalf("unexpected body: %+v", body.Error)
	}
}