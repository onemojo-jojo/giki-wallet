package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hash-walker/giki-wallet/internal/common"
)

func TestAuthenticate_WithoutCredentials_Returns401JSON(t *testing.T) {
	h := NewHandler(&Service{jwtSecret: "test-jwt-secret"}, nil, "", nil)

	handlerCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
	rec := httptest.NewRecorder()

	h.Authenticate(next).ServeHTTP(rec, req)

	if handlerCalled {
		t.Fatal("expected wrapped handler not to be called")
	}

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected status %d, got %d", http.StatusUnauthorized, rec.Code)
	}

	contentType := rec.Header().Get("Content-Type")
	if !strings.Contains(contentType, "application/json") {
		t.Fatalf("expected JSON Content-Type, got %q", contentType)
	}

	var body common.APIResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("failed to decode response body: %v", err)
	}

	if body.Success {
		t.Fatal("expected success=false in API error envelope")
	}
	if body.Error == nil {
		t.Fatal("expected error object in API error envelope")
	}
}
