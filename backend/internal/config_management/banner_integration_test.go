package config_management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestJazzCashBannerPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	svc := NewService(pool)
	banner := func() string {
		rec := httptest.NewRecorder()
		NewHandler(svc).GetJazzCashBanner(rec, httptest.NewRequest(http.MethodGet, "/payment/jazzcash-banner", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}

	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.system_configs WHERE key = $1`, JazzCashDownBannerKey)
	require.NoError(t, err)
	require.Contains(t, banner(), `"enabled":false`, "missing setting means off")

	require.NoError(t, svc.Initialize(ctx))
	require.Contains(t, banner(), `"enabled":false`, "seeded off")

	require.NoError(t, svc.UpdateConfig(ctx, JazzCashDownBannerKey, "true"))
	require.NoError(t, svc.Initialize(ctx))
	require.Contains(t, banner(), `"enabled":true`, "restart must keep the admin's choice")

	require.NoError(t, svc.UpdateConfig(ctx, JazzCashDownBannerKey, "false"))
	require.Contains(t, banner(), `"enabled":false`)
}
