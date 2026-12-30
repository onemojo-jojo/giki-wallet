package config_management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestSettingChangesAreAuditedPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	svc := NewService(pool)
	require.NoError(t, svc.Initialize(ctx))
	t.Cleanup(func() { _ = svc.UpdateConfig(ctx, JazzCashDownBannerKey, "false") })
	userAgent := "audit-test-" + uuid.NewString()
	admin := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO giki_wallet.users (id, name, email, phone_number, password_hash, user_type)
		VALUES ($1, 'Audit Test', $2, $3, 'x', 'SUPER_ADMIN')`, admin, userAgent+"@example.test", admin.String()[:18])
	require.NoError(t, err)

	put := func(h *Handler, key string) int {
		r := chi.NewRouter()
		r.Put("/{key}", h.UpdateConfig)
		req := httptest.NewRequest(http.MethodPut, "/"+key, strings.NewReader(`{"value":"true"}`))
		req.Header.Set("User-Agent", userAgent)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(auth.WithUser(ctx, admin, "SUPER_ADMIN")))
		return rec.Code
	}
	h := NewHandler(svc)
	h.SetAudit(audit.NewService(pool))
	require.Equal(t, http.StatusOK, put(h, JazzCashDownBannerKey))
	require.Equal(t, http.StatusInternalServerError, put(h, "NO_SUCH_KEY"))

	rows, err := pool.Query(ctx, `SELECT status || ' ' || (details->>'key') || ' ' || (details->>'value') || ' ' || (actor_id = $2)
		FROM giki_wallet.system_audit_logs WHERE action = 'ADMIN_UPDATE_SETTING' AND user_agent = $1 ORDER BY status DESC`, userAgent, admin)
	require.NoError(t, err)
	var got []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		got = append(got, s)
	}
	require.Equal(t, []string{"SUCCESS JAZZCASH_DOWN_BANNER true true", "FAILURE NO_SUCH_KEY true true"}, got)

	// A lost record must not undo or hide the change.
	closed, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	closed.Close()
	h.SetAudit(audit.NewService(closed))
	require.Equal(t, http.StatusOK, put(h, JazzCashDownBannerKey))
}
