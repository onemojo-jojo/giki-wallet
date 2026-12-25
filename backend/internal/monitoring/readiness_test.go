package monitoring

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func readinessPool(t *testing.T, databaseURL string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func testDatabaseURL(t *testing.T) string {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	return databaseURL
}

func requireUnavailable(t *testing.T, handler http.Handler) {
	t.Helper()
	rec := httptest.NewRecorder()
	start := time.Now()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	require.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	// The exact body: no error text, host or user name may leak.
	require.Equal(t, `{"status":"unavailable"}`, rec.Body.String())
}

func TestReadinessFailsWhenDatabaseIsUnreachable(t *testing.T) {
	requireUnavailable(t, Readiness(readinessPool(t, "postgres://private-user:x@127.0.0.1:1/private-db", 1)))
}

func TestReadinessFollowsPoolAvailability(t *testing.T) {
	pool := readinessPool(t, testDatabaseURL(t), 1)
	handler := Readiness(pool)

	held, err := pool.Acquire(context.Background())
	require.NoError(t, err)
	requireUnavailable(t, handler)
	held.Release()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `{"status":"ready"}`, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
}

func TestReadinessSharesOneCheckBetweenConcurrentRequests(t *testing.T) {
	pool := readinessPool(t, testDatabaseURL(t), 1)
	handler := Readiness(pool)
	held, err := pool.Acquire(context.Background())
	require.NoError(t, err)
	defer held.Release()

	before := pool.Stat().CanceledAcquireCount()
	start := time.Now()
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ready", nil))
		}()
	}
	wg.Wait()
	require.Less(t, time.Since(start), 2*time.Second)
	// Each check that finds the pool full is one canceled acquisition.
	require.Equal(t, int64(1), pool.Stat().CanceledAcquireCount()-before)
}
