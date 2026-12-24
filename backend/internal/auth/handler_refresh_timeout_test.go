package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// A timeout says nothing about the refresh token, so it must not sign the user out.
func TestRefreshTimeoutKeepsCookie(t *testing.T) {
	tests := []struct {
		name     string
		deadline time.Duration
		status   int
	}{
		{"request deadline", 100 * time.Millisecond, http.StatusGatewayTimeout},
		{"pool timeout", 30 * time.Second, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			cfg, err := pgxpool.ParseConfig("postgres://test:test@127.0.0.1:1/none")
			require.NoError(t, err)
			cfg.BeforeConnect = func(context.Context, *pgx.ConnConfig) error {
				<-release
				return errors.New("no database in this test")
			}
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			t.Cleanup(func() { close(release) })

			handler := NewHandler(NewService(pool, "secret", nil), nil, "", nil)
			req := httptest.NewRequest(http.MethodPost, "/auth/refresh", nil)
			req.AddCookie(&http.Cookie{Name: refreshTokenCookieName, Value: "still-valid"})
			rec := httptest.NewRecorder()
			middleware.RequestDeadline(tt.deadline)(http.HandlerFunc(handler.RefreshToken)).ServeHTTP(rec, req)

			require.Equal(t, tt.status, rec.Code, rec.Body.String())
			require.Empty(t, rec.Header().Values("Set-Cookie"))
		})
	}
}
