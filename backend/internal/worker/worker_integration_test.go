// Package worker includes PostgreSQL integration tests gated by TEST_DATABASE_URL.
//
// CI / disposable database (all required when running integration tests):
//   - TEST_DATABASE_URL — connection string for a dedicated disposable Postgres instance only.
//   - WORKER_TEST_EXPECT_DATABASE — must equal SELECT current_database() on that connection.
//   - WORKER_TEST_EXPECT_USER — must equal SELECT current_user on that connection.
//
// When WORKER_TEST_EXPECT_* are unset, defaults match the local Issue #47 disposable DB
// (giki_wallet_issue47_test / giki_issue47). Names containing "test" are not treated as disposable.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const (
	defaultWorkerTestExpectDatabase = "giki_wallet_issue47_test"
	defaultWorkerTestExpectUser     = "giki_issue47"
)

// Env vars read by worker PostgreSQL integration tests (see package comment).
const (
	envTestDatabaseURL          = "TEST_DATABASE_URL"
	envWorkerTestExpectDatabase = "WORKER_TEST_EXPECT_DATABASE"
	envWorkerTestExpectUser     = "WORKER_TEST_EXPECT_USER"
)

var workerTestPostgresIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// openWorkerTestPool opens TEST_DATABASE_URL after lease-column and identity checks.
//
// Each call TRUNCATEs giki_wallet.jobs on the verified disposable database. These tests assume
// serial execution within the worker package; do not add t.Parallel() unless isolation is redesigned.
func openWorkerTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv(envTestDatabaseURL)
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	requireLeaseColumns(t, pool)
	requireDisposableWorkerTestDatabase(t, pool)
	resetWorkerTestJobTable(t, pool)
	return pool
}

func workerTestExpectedIdentity(t *testing.T) (databaseName, userName string) {
	t.Helper()
	databaseName = strings.TrimSpace(os.Getenv(envWorkerTestExpectDatabase))
	if databaseName == "" {
		databaseName = defaultWorkerTestExpectDatabase
	}
	userName = strings.TrimSpace(os.Getenv(envWorkerTestExpectUser))
	if userName == "" {
		userName = defaultWorkerTestExpectUser
	}
	require.True(t, workerTestPostgresIdentifier.MatchString(databaseName),
		"%s is missing or malformed (got %q)", envWorkerTestExpectDatabase, databaseName)
	require.True(t, workerTestPostgresIdentifier.MatchString(userName),
		"%s is missing or malformed (got %q)", envWorkerTestExpectUser, userName)
	return databaseName, userName
}

func requireDisposableWorkerTestDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	expectDB, expectUser := workerTestExpectedIdentity(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var actualDB, actualUser string
	err := pool.QueryRow(ctx, `SELECT current_database(), current_user`).Scan(&actualDB, &actualUser)
	require.NoError(t, err)

	require.Equal(t, expectDB, actualDB,
		fmt.Sprintf("refusing destructive test helpers: connected database %q does not match expected %q (%s / connection identity check)",
			actualDB, expectDB, envWorkerTestExpectDatabase))
	require.Equal(t, expectUser, actualUser,
		fmt.Sprintf("refusing destructive test helpers: connected user %q does not match expected %q (%s / connection identity check)",
			actualUser, expectUser, envWorkerTestExpectUser))
}

func resetWorkerTestJobTable(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := pool.Exec(ctx, `TRUNCATE giki_wallet.jobs RESTART IDENTITY CASCADE`)
	require.NoError(t, err)
}

func fetchNextJobExpectID(t *testing.T, q *workerdb.Queries, owner string, want uuid.UUID) workerdb.GikiWalletJob {
	t.Helper()
	job, err := q.FetchNextJob(context.Background(), common.StringToText(owner))
	require.NoError(t, err)
	require.Equal(t, want, job.ID)
	return job
}

func requireLeaseColumns(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var exists bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = 'giki_wallet' AND table_name = 'jobs' AND column_name = 'locked_until'
		)`).Scan(&exists)
	require.NoError(t, err)
	if !exists {
		t.Skip("migration 026 (job leases) is not applied on TEST_DATABASE_URL")
	}
}

func insertPendingJob(t *testing.T, q *workerdb.Queries, jobType string, payload any) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	id, err := q.CreateJob(ctx, workerdb.CreateJobParams{
		JobType: jobType,
		Payload: body,
		RunAt:   time.Now().Add(-time.Minute),
	})
	require.NoError(t, err)
	return id
}

func jobStatus(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) string {
	t.Helper()
	ctx := context.Background()
	var status string
	err := pool.QueryRow(ctx, `SELECT status FROM giki_wallet.jobs WHERE id = $1`, id).Scan(&status)
	require.NoError(t, err)
	return status
}

func TestReclaimStaleProcessingJob(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)
	owner := common.StringToText("worker-stale-reclaim")

	id, err := q.CreateJob(context.Background(), workerdb.CreateJobParams{
		JobType: "SEND_ACCOUNT_CREATED_EMAIL",
		Payload: []byte(`{"email":"test-reclaim-` + uuid.NewString() + `@example.com"}`),
		RunAt:   time.Now().Add(-48 * time.Hour),
	})
	require.NoError(t, err)

	job, err := q.FetchNextJob(context.Background(), owner)
	require.NoError(t, err)
	require.Equal(t, id, job.ID)

	_, err = pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs
		SET locked_until = NOW() - INTERVAL '1 minute'
		WHERE id = $1`, id)
	require.NoError(t, err)

	reclaimed, err := q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)
	require.Contains(t, reclaimed, id)
	require.Equal(t, "PENDING", jobStatus(t, pool, id))
}

func TestPendingJobsAreNotReclaimed(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	id := insertPendingJob(t, q, "SEND_ACCOUNT_CREATED_EMAIL", map[string]string{"email": "a@example.com"})

	reclaimed, err := q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)
	require.NotContains(t, reclaimed, id)
	require.Equal(t, "PENDING", jobStatus(t, pool, id))
}

func TestFreshProcessingJobsAreNotReclaimed(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	id := insertPendingJob(t, q, "SEND_ACCOUNT_CREATED_EMAIL", map[string]string{"email": "b@example.com"})
	_ = fetchNextJobExpectID(t, q, "worker-fresh-lock", id)

	reclaimed, err := q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)
	require.NotContains(t, reclaimed, id)
	require.Equal(t, "PROCESSING", jobStatus(t, pool, id))
}

func TestConcurrentRecoveryDoesNotDoubleReclaim(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)
	owner := common.StringToText("worker-recover-race")

	id := insertPendingJob(t, q, "SEND_ACCOUNT_CREATED_EMAIL", map[string]string{"email": "c@example.com"})
	_ = fetchNextJobExpectID(t, q, owner.String, id)

	_, err := pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs SET locked_until = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)

	const workers = 8
	var wg sync.WaitGroup
	results := make([][]uuid.UUID, workers)
	reclaimErrs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reclaimed, reclaimErr := q.ReclaimStaleProcessingJobs(context.Background())
			if reclaimErr != nil {
				reclaimErrs <- reclaimErr
				return
			}
			results[idx] = reclaimed
		}(i)
	}
	wg.Wait()
	close(reclaimErrs)
	for reclaimErr := range reclaimErrs {
		require.NoError(t, reclaimErr)
	}

	seen := 0
	for _, batch := range results {
		for _, got := range batch {
			if got == id {
				seen++
			}
		}
	}
	require.Equal(t, 1, seen)
	require.Equal(t, "PENDING", jobStatus(t, pool, id))
}

func TestConcurrentWorkersCannotClaimSamePendingJob(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	id, err := q.CreateJob(context.Background(), workerdb.CreateJobParams{
		JobType: "SEND_ACCOUNT_CREATED_EMAIL",
		Payload: []byte(`{"email":"concurrent-` + uuid.NewString() + `@example.com"}`),
		RunAt:   time.Now().Add(-48 * time.Hour),
	})
	require.NoError(t, err)

	const claimers = 12
	var wg sync.WaitGroup
	claims := make(chan uuid.UUID, claimers)
	for i := range claimers {
		wg.Add(1)
		go func(workerN int) {
			defer wg.Done()
			job, err := q.FetchNextJob(context.Background(), common.StringToText(uuid.NewString()))
			if errors.Is(err, pgx.ErrNoRows) {
				return
			}
			require.NoError(t, err)
			claims <- job.ID
		}(i)
	}
	wg.Wait()
	close(claims)

	matchCount := 0
	for claimed := range claims {
		if claimed == id {
			matchCount++
		}
	}
	require.Equal(t, 1, matchCount)
}

func TestDrainingSkipsNewJobClaims(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)
	w.draining.Store(true)

	id := insertPendingJob(t, w.q, "UNKNOWN_JOB", map[string]string{})
	w.processNextJob(context.Background())
	require.Equal(t, "PENDING", jobStatus(t, pool, id))
}

func TestPruneFailedJobsRespectsRetention(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)
	ctx := context.Background()

	keepID, err := q.CreateJob(ctx, workerdb.CreateJobParams{
		JobType: "SEND_ACCOUNT_CREATED_EMAIL",
		Payload: []byte(`{}`),
		RunAt:   time.Now(),
	})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.jobs
		SET status = 'FAILED', updated_at = NOW() - INTERVAL '2 days'
		WHERE id = $1`, keepID)
	require.NoError(t, err)

	pruneID, err := q.CreateJob(ctx, workerdb.CreateJobParams{
		JobType: "SEND_ACCOUNT_CREATED_EMAIL",
		Payload: []byte(`{}`),
		RunAt:   time.Now(),
	})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE giki_wallet.jobs
		SET status = 'FAILED', updated_at = NOW() - INTERVAL '8 days'
		WHERE id = $1`, pruneID)
	require.NoError(t, err)

	require.NoError(t, q.PruneFailedJobs(ctx))

	var keepCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.jobs WHERE id = $1`, keepID).Scan(&keepCount)
	require.NoError(t, err)
	require.Equal(t, 1, keepCount)

	var pruneCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.jobs WHERE id = $1`, pruneID).Scan(&pruneCount)
	require.NoError(t, err)
	require.Equal(t, 0, pruneCount)
}