package auth

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hash-walker/giki-wallet/internal/user/user_db"
)

func TestToRefreshTokenResponseOmitsUserIdentity(t *testing.T) {
	body, err := json.Marshal(ToRefreshTokenResponse(TokenPairs{
		AccessToken:  "access-token",
		RefreshToken: "refresh-token",
		ExpiresAt:    time.Hour,
	}))
	if err != nil {
		t.Fatalf("marshal refresh response: %v", err)
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal refresh response: %v", err)
	}

	for _, key := range []string{"id", "name", "email", "phone_number", "user_type", "created_at"} {
		if _, ok := payload[key]; ok {
			t.Fatalf("refresh response must not include %q", key)
		}
	}

	authRaw, ok := payload["auth"]
	if !ok {
		t.Fatal("refresh response must include auth")
	}

	var auth AuthTokens
	if err := json.Unmarshal(authRaw, &auth); err != nil {
		t.Fatalf("unmarshal auth block: %v", err)
	}
	if auth.AccessToken != "access-token" {
		t.Fatalf("expected access token, got %q", auth.AccessToken)
	}
	if auth.ExpiresAt != time.Hour {
		t.Fatalf("expected expires_at %v, got %v", time.Hour, auth.ExpiresAt)
	}
}

func TestToLoginResponseUnchangedForSignInShape(t *testing.T) {
	userID := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	body, err := json.Marshal(ToLoginResponse(LoginResult{
		User: user_db.GikiWalletUser{
			ID:        userID,
			Name:      "Test User",
			Email:     "test@example.com",
			UserType:  "STUDENT",
			CreatedAt: time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC),
		},
		Tokens: TokenPairs{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			ExpiresAt:    time.Hour,
		},
	}))
	if err != nil {
		t.Fatalf("marshal login response: %v", err)
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal login response: %v", err)
	}

	for _, key := range []string{"id", "name", "email", "user_type", "auth"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("login-shaped response must include %q", key)
		}
	}
}
