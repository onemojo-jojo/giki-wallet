package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/common"
)

func TestRequestDeadlineJSONWhenNoWrite(t *testing.T) {
	handler := RequestDeadline(20 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), requestIDKey, "test-req"))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status=%d want 504", rec.Code)
	}

	var body common.APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	errObj, ok := body.Error.(map[string]interface{})
	if !ok {
		t.Fatalf("unexpected error shape: %T", body.Error)
	}
	if errObj["code"] != "REQUEST_TIMEOUT" {
		t.Fatalf("code=%v", errObj["code"])
	}
}

func TestRequestDeadlineSkipsWhenHandlerWrote(t *testing.T) {
	handler := RequestDeadline(time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
		time.Sleep(5 * time.Millisecond)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestRequestDeadlineRedirectPending(t *testing.T) {
	handler := WithPaymentAppURL("https://app.example")(
		RequestDeadline(20*time.Millisecond, WithRedirectPending())(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
			}),
		),
	)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status=%d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "https://app.example/payment/pending" {
		t.Fatalf("location=%q", loc)
	}
}

func TestRequestDeadlineDoesNot504OnParentCancel(t *testing.T) {
	handler := RequestDeadline(50 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))

	parent, cancel := context.WithCancel(context.Background())
	cancel()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(parent, requestIDKey, "test-cancel"))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code == http.StatusGatewayTimeout {
		t.Fatalf("unexpected 504 on parent cancellation, status=%d", rec.Code)
	}
}
