package monitoring

import (
	"context"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"
)

const readinessTimeout = 1500 * time.Millisecond

// Readiness reports whether requests can get a working database connection. It is
// separate from /health on purpose: Docker and deploy.sh act on /health, and
// restarting the backend does not fix a database outage.
//
// The endpoint is public, so concurrent requests share one check and can never use
// more than one pool connection, and the response does not say what failed.
func Readiness(pool *pgxpool.Pool) http.HandlerFunc {
	var checks singleflight.Group
	return func(w http.ResponseWriter, _ *http.Request) {
		_, err, _ := checks.Do("database", func() (any, error) {
			// Not the request's context: other requests may be waiting on this check.
			ctx, cancel := context.WithTimeout(context.Background(), readinessTimeout)
			defer cancel()
			err := pool.Ping(ctx)
			if err != nil {
				log.Printf("READINESS: database check failed: %v", err)
			}
			return nil, err
		})

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"status":"unavailable"}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ready"}`)
	}
}
