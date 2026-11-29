package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/stretchr/testify/require"
)

func signHS256Token(t *testing.T, secret string, claims CustomClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	require.NoError(t, err)
	return signed
}

func requireInvalidTokenError(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var appErr *commonerrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, ErrInvalidToken.Code, appErr.Code)
}

func baseClaims(userID uuid.UUID, userType string) CustomClaims {
	return CustomClaims{
		UserType: userType,
		Email:    "user@example.test",
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "giki-wallet",
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(time.Now().UTC()),
			ExpiresAt: jwt.NewNumericDate(time.Now().UTC().Add(time.Hour)),
		},
	}
}

func TestValidateJWT(t *testing.T) {
	const secret = "unit-test-jwt-secret"
	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")

	t.Run("valid token", func(t *testing.T) {
		token := signHS256Token(t, secret, baseClaims(userID, RoleStudent))
		claims, err := ValidateJWT(token, secret)
		require.NoError(t, err)
		require.Equal(t, RoleStudent, claims.UserType)
		require.Equal(t, userID.String(), claims.Subject)
	})

	t.Run("expired token", func(t *testing.T) {
		claims := baseClaims(userID, RoleStudent)
		claims.ExpiresAt = jwt.NewNumericDate(time.Now().UTC().Add(-time.Hour))
		token := signHS256Token(t, secret, claims)
		_, err := ValidateJWT(token, secret)
		requireInvalidTokenError(t, err)
	})

	t.Run("malformed token", func(t *testing.T) {
		_, err := ValidateJWT("not.a.jwt", secret)
		requireInvalidTokenError(t, err)
	})

	t.Run("invalid signature", func(t *testing.T) {
		token := signHS256Token(t, "other-secret", baseClaims(userID, RoleStudent))
		_, err := ValidateJWT(token, secret)
		requireInvalidTokenError(t, err)
	})

	t.Run("empty token", func(t *testing.T) {
		_, err := ValidateJWT("", secret)
		requireInvalidTokenError(t, err)
	})
}

func TestGetBearerToken(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		want    string
		wantErr error
	}{
		{name: "valid", header: "Bearer abc.def.ghi", want: "abc.def.ghi"},
		{name: "empty", header: "", wantErr: ErrMissingAuthHeader},
		{name: "missing bearer prefix", header: "Token xyz", wantErr: ErrMalformedAuthHeader},
		{name: "only bearer word", header: "Bearer", wantErr: ErrMalformedAuthHeader},
		{name: "extra segments", header: "Bearer a b", wantErr: ErrMalformedAuthHeader},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GetBearerToken(tt.header)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestGetTokenFromRequest(t *testing.T) {
	t.Run("authorization header bearer", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer header-token")
		got, err := getTokenFromRequest(r)
		require.NoError(t, err)
		require.Equal(t, "header-token", got)
	})

	t.Run("cookie fallback", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: "token", Value: "cookie-token"})
		got, err := getTokenFromRequest(r)
		require.NoError(t, err)
		require.Equal(t, "cookie-token", got)
	})

	t.Run("header preferred over cookie", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer header-token")
		r.AddCookie(&http.Cookie{Name: "token", Value: "cookie-token"})
		got, err := getTokenFromRequest(r)
		require.NoError(t, err)
		require.Equal(t, "header-token", got)
	})

	t.Run("missing credentials", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		_, err := getTokenFromRequest(r)
		require.ErrorIs(t, err, ErrMissingAuthHeader)
	})

	t.Run("malformed authorization header falls through to cookie", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "NotBearer x")
		r.AddCookie(&http.Cookie{Name: "token", Value: "cookie-token"})
		got, err := getTokenFromRequest(r)
		require.NoError(t, err)
		require.Equal(t, "cookie-token", got)
	})
}

type apiErrorBody struct {
	Success bool `json:"success"`
	Error   struct {
		Code string `json:"code"`
	} `json:"error"`
}

func decodeAPIErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var parsed apiErrorBody
	require.NoError(t, json.Unmarshal(body, &parsed))
	return parsed.Error.Code
}

func TestRequireRoleMiddleware(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	t.Run("missing role in context", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		RequireRole(RoleFinanceAdmin)(next).ServeHTTP(rr, req)
		require.Equal(t, http.StatusUnauthorized, rr.Code)
		require.Equal(t, "UNAUTHORIZED", decodeAPIErrorCode(t, rr.Body.Bytes()))
	})

	t.Run("allowed role", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		ctx := contextWithRole(req.Context(), RoleFinanceAdmin)
		RequireRole(RoleFinanceAdmin)(next).ServeHTTP(rr, req.WithContext(ctx))
		require.Equal(t, http.StatusTeapot, rr.Code)
	})

	t.Run("disallowed role", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		ctx := contextWithRole(req.Context(), RoleStudent)
		RequireRole(RoleFinanceAdmin)(next).ServeHTTP(rr, req.WithContext(ctx))
		require.Equal(t, http.StatusForbidden, rr.Code)
		require.Equal(t, "FORBIDDEN", decodeAPIErrorCode(t, rr.Body.Bytes()))
	})

	t.Run("super admin bypasses allowed list", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		ctx := contextWithRole(req.Context(), RoleSuperAdmin)
		RequireRole(RoleFinanceAdmin)(next).ServeHTTP(rr, req.WithContext(ctx))
		require.Equal(t, http.StatusTeapot, rr.Code)
	})
}

func contextWithRole(ctx context.Context, role string) context.Context {
	return context.WithValue(ctx, userRoleKey, role)
}
