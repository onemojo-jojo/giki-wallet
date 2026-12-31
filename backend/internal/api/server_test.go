package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/config_management"
	"github.com/hash-walker/giki-wallet/internal/feedback"
	"github.com/hash-walker/giki-wallet/internal/github"
	"github.com/hash-walker/giki-wallet/internal/payment"
	"github.com/hash-walker/giki-wallet/internal/transport"
	"github.com/hash-walker/giki-wallet/internal/user"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const routerTestSecret = "router-test-secret"

// deadlineRecorder captures the deadline each request carries when it reaches the pool.
type deadlineRecorder struct {
	mu        sync.Mutex
	remaining []time.Duration
}

func (d *deadlineRecorder) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	remaining := time.Duration(-1)
	if deadline, ok := ctx.Deadline(); ok {
		remaining = time.Until(deadline)
	}
	d.remaining = append(d.remaining, remaining)
	return ctx
}

func (d *deadlineRecorder) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func (d *deadlineRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (d *deadlineRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (d *deadlineRecorder) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.remaining = nil
}

func (d *deadlineRecorder) first(t *testing.T) time.Duration {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	require.NotEmpty(t, d.remaining, "the handler never reached the database")
	return d.remaining[0]
}

// newTestServer mounts the production router over real handlers. The pool refuses to
// connect, so handlers run up to their first query without needing PostgreSQL.
func newTestServer(t *testing.T) (*Server, *deadlineRecorder) {
	t.Helper()
	recorder := &deadlineRecorder{}
	cfg, err := pgxpool.ParseConfig("postgres://test:test@127.0.0.1:1/none")
	require.NoError(t, err)
	cfg.ConnConfig.Tracer = recorder
	cfg.BeforeConnect = func(context.Context, *pgx.ConnConfig) error { return errors.New("no database in this test") }
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	jobs := worker.NewWorker(pool, nil)
	auditService := audit.NewService(pool)
	configService := config_management.NewService(pool)
	walletService := wallet.NewService(pool, "ledger-secret")
	paymentService := payment.NewService(pool, nil, walletService, payment.NewRateLimiter(1), configService, "https://app.test", jobs)

	server := NewServer(
		user.NewHandler(user.NewService(pool, jobs), auditService, nil),
		auth.NewHandler(auth.NewService(pool, routerTestSecret, jobs), auditService, "", nil),
		payment.NewHandler(paymentService, walletService),
		transport.NewHandler(transport.NewService(pool, walletService, jobs, time.UTC), auditService, nil),
		wallet.NewHandler(walletService),
		jobs,
		auditService,
		audit.NewHandler(auditService),
		config_management.NewHandler(configService),
		feedback.NewHandler(feedback.NewService(pool)),
		github.NewHandler(github.NewContributorCache(nil)),
	)
	require.NotPanics(t, server.MountRoutes)
	return server, recorder
}

func serveAs(t *testing.T, s *Server, method, path, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if strings.HasPrefix(path, "/booking/") {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if role != "" {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, auth.CustomClaims{
			UserType: role,
			RegisteredClaims: jwt.RegisteredClaims{
				Subject:   uuid.NewString(),
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			},
		}).SignedString([]byte(routerTestSecret))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Router.ServeHTTP(rec, req)
	return rec
}

func requireJSONError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Empty(t, rec.Header().Get("Location"), "API errors must not redirect")
	var body struct {
		Success bool `json:"success"`
		Error   struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.False(t, body.Success)
	require.Equal(t, code, body.Error.Code)
}

const verifyPath = "/admin/transactions/gateway/T123/verify"

func TestRouterHealth(t *testing.T) {
	server, _ := newTestServer(t)
	rec := serveAs(t, server, http.MethodGet, "/health", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "OK", rec.Body.String())
}

func TestRouterRejectsUnauthenticatedRequestsWithJSON(t *testing.T) {
	server, _ := newTestServer(t)
	for _, route := range [][2]string{
		{http.MethodGet, "/admin/dashboard"},
		{http.MethodGet, "/admin/transactions/gateway"},
		{http.MethodPost, verifyPath},
		{http.MethodPost, "/payment/topup"},
		{http.MethodGet, "/payment/status/T123"},
		{http.MethodGet, "/payment/status/key/" + uuid.NewString()},
		{http.MethodGet, "/payment/limit"},
		{http.MethodGet, "/payment/jazzcash-banner"},
	} {
		t.Run(route[0]+" "+route[1], func(t *testing.T) {
			requireJSONError(t, serveAs(t, server, route[0], route[1], "", ""), http.StatusUnauthorized, "MISSING_AUTH_HEADER")
		})
	}
}

func TestRouterAdminRoleChecks(t *testing.T) {
	server, _ := newTestServer(t)
	for _, role := range []string{auth.RoleStudent, auth.RoleEmployee} {
		requireJSONError(t, serveAs(t, server, http.MethodGet, "/admin/dashboard", role, ""), http.StatusForbidden, "FORBIDDEN")
		requireJSONError(t, serveAs(t, server, http.MethodPost, verifyPath, role, ""), http.StatusForbidden, "FORBIDDEN")
	}
	for _, role := range []string{auth.RoleSuperAdmin, auth.RoleTransportAdmin, auth.RoleFinanceAdmin} {
		rec := serveAs(t, server, http.MethodGet, "/admin/dashboard", role, "")
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "Admin Dashboard", rec.Body.String())
	}
	// The narrower role check nested under /admin still applies.
	requireJSONError(t, serveAs(t, server, http.MethodPut, "/admin/transport/quota-overrides", auth.RoleFinanceAdmin, "{}"),
		http.StatusForbidden, "FORBIDDEN")
}

func TestRouterDeadlines(t *testing.T) {
	server, recorder := newTestServer(t)
	topUp := `{"idempotency_key":"` + uuid.NewString() + `","amount":100,"method":"CARD"}`

	tests := []struct {
		method, path, role, body string
		want                     time.Duration
	}{
		{http.MethodPost, verifyPath, auth.RoleFinanceAdmin, "", 90 * time.Second},
		{http.MethodGet, "/admin/transactions/gateway/T123/logs", auth.RoleFinanceAdmin, "", 30 * time.Second},
		{http.MethodGet, "/admin/settings", auth.RoleSuperAdmin, "", 30 * time.Second},
		{http.MethodPost, "/payment/topup", auth.RoleStudent, topUp, 120 * time.Second},
		{http.MethodGet, "/payment/status/T123", auth.RoleStudent, "", 45 * time.Second},
		{http.MethodGet, "/payment/status/key/" + uuid.NewString(), auth.RoleStudent, "", 45 * time.Second},
		{http.MethodGet, "/payment/page/T123", "", "", 45 * time.Second},
		{http.MethodGet, "/payment/jazzcash-banner", auth.RoleStudent, "", 30 * time.Second},
		{http.MethodPost, "/booking/payment/response", "", "pp_TxnRefNo=T123", 90 * time.Second},
		{http.MethodPost, "/booking/payment/response/", "", "pp_TxnRefNo=T123", 90 * time.Second},
		{http.MethodGet, "/transport/routes", "", "", 30 * time.Second},
		{http.MethodGet, "/wallet/balance", auth.RoleStudent, "", 30 * time.Second},
		// Transactions wait at most 5s for a connection, whatever the route allows.
		{http.MethodDelete, "/transport/holds/active", auth.RoleStudent, "", 5 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			recorder.reset()
			serveAs(t, server, tt.method, tt.path, tt.role, tt.body)
			got := recorder.first(t)
			require.LessOrEqual(t, got, tt.want)
			require.Greater(t, got, tt.want-3*time.Second)
		})
	}
}
