package worker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/mailer"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Test jobs are due since 1970, so they are always claimed before any other row.
func addJob(t *testing.T, pool *pgxpool.Pool, jobType, payload string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(context.Background(), `
		INSERT INTO giki_wallet.jobs (job_type, payload, run_at) VALUES ($1, $2, 'epoch') RETURNING id`,
		jobType, payload).Scan(&id))
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `DELETE FROM giki_wallet.jobs WHERE id = $1`, id)
		require.NoError(t, err)
	})
	return id
}

func makeDue(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `UPDATE giki_wallet.jobs SET run_at = 'epoch' WHERE id = $1`, id)
	require.NoError(t, err)
}

func claim(t *testing.T, w *JobWorker, id uuid.UUID) workerdb.GikiWalletJob {
	t.Helper()
	makeDue(t, w.dbPool, id)
	job, err := w.claimJob(context.Background())
	require.NoError(t, err)
	require.Equal(t, id, job.ID)
	return job
}

func readJob(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) (job workerdb.GikiWalletJob) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT status, retry_count, last_error, updated_at FROM giki_wallet.jobs WHERE id = $1`, id).
		Scan(&job.Status, &job.RetryCount, &job.LastError, &job.UpdatedAt))
	return job
}

// ageClaim makes a claim look as old as age and returns it as its worker would hold it.
func ageClaim(t *testing.T, pool *pgxpool.Pool, job workerdb.GikiWalletJob, age time.Duration) workerdb.GikiWalletJob {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(), `
		UPDATE giki_wallet.jobs SET updated_at = clock_timestamp() - $2::interval WHERE id = $1 RETURNING updated_at`,
		job.ID, age).Scan(&job.UpdatedAt))
	return job
}

const staleAge = staleJobAfter + time.Second

func TestStaleAttemptCannotChangeNewerAttempt(t *testing.T) {
	writes := map[string]func(*JobWorker, workerdb.GikiWalletJob){
		"complete": func(w *JobWorker, job workerdb.GikiWalletJob) { w.finishJob(job, nil) },
		"fail":     func(w *JobWorker, job workerdb.GikiWalletJob) { w.finishJob(job, errors.New("late failure")) },
		"release":  func(w *JobWorker, job workerdb.GikiWalletJob) { w.releaseJob(job) },
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			pool := openWorkerTestPool(t)
			w := NewWorker(pool, nil) // the same worker makes both attempts
			id := addJob(t, pool, "TEST", "{}")

			first := ageClaim(t, pool, claim(t, w, id), staleAge)
			w.recoverStaleJobs(context.Background())
			write(w, first)
			require.Equal(t, "PENDING", readJob(t, pool, id).Status, "the job waits for its next attempt")

			second := claim(t, w, id)
			require.NotEqual(t, first.UpdatedAt, second.UpdatedAt)
			before := readJob(t, pool, id)
			write(w, first)
			require.Equal(t, before, readJob(t, pool, id), "the running attempt must be left alone")

			w.finishJob(second, nil)
			require.Equal(t, "COMPLETED", readJob(t, pool, id).Status)
		})
	}
}

// The timestamp must survive the trip through Go exactly, and each claim must get a new one
// even if the clock of the database stands still or goes back.
func TestEveryClaimHasItsOwnTimestamp(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)
	id := addJob(t, pool, "TEST", "{}")
	_, err := pool.Exec(context.Background(),
		`UPDATE giki_wallet.jobs SET updated_at = date_trunc('second', NOW()) + INTERVAL '1 hour 0.123457 seconds' WHERE id = $1`, id)
	require.NoError(t, err)

	last := readJob(t, pool, id).UpdatedAt
	for range 50 {
		job := claim(t, w, id)
		require.True(t, job.UpdatedAt.After(last), "%s is not after %s", job.UpdatedAt, last)
		last = job.UpdatedAt
		w.releaseJob(job)
		require.Equal(t, "PENDING", readJob(t, pool, id).Status)
	}
	require.Zero(t, readJob(t, pool, id).RetryCount, "a job that never started keeps its retries")
}

func TestJobIsRecoveredAfterRestart(t *testing.T) {
	pool := openWorkerTestPool(t)
	id := addJob(t, pool, reconcilePaymentJob, `{"txn_ref_no":"restart-test","attempt":1}`)
	dead := claim(t, NewWorker(pool, nil), id) // this worker never reports back

	w := NewWorker(pool, nil)
	runs := 0
	w.SetReconciler(func(context.Context, string, int) error { runs++; return nil })

	// Up to the limits, its worker may still be alive.
	ageClaim(t, pool, dead, reconcileTimeLimit+2*jobQueryTimeout)
	w.recoverStaleJobs(context.Background())
	require.Equal(t, "PROCESSING", readJob(t, pool, id).Status)

	ageClaim(t, pool, dead, staleAge)
	w.recoverStaleJobs(context.Background())
	job := readJob(t, pool, id)
	require.Equal(t, "PENDING", job.Status)
	require.EqualValues(t, 1, job.RetryCount)

	makeDue(t, pool, id)
	w.processNextJob(context.Background())
	require.Equal(t, 1, runs)
	require.Equal(t, "COMPLETED", readJob(t, pool, id).Status)
}

func TestRecoveryUsesTheRetryBudget(t *testing.T) {
	pool := openWorkerTestPool(t)
	w := NewWorker(pool, nil)
	id := addJob(t, pool, "TEST", "{}")
	for _, want := range []string{"PENDING", "PENDING", "PENDING", "FAILED"} {
		ageClaim(t, pool, claim(t, w, id), staleAge)
		w.recoverStaleJobs(context.Background())
		require.Equal(t, want, readJob(t, pool, id).Status)
	}
	require.EqualValues(t, 4, readJob(t, pool, id).RetryCount)
}

// The query in ROLLOUT.md must count exactly the jobs that the recovery will pick up.
func TestRolloutQueryMatchesRecovery(t *testing.T) {
	doc, err := os.ReadFile("ROLLOUT.md")
	require.NoError(t, err)
	_, rest, found := strings.Cut(strings.ReplaceAll(string(doc), "\r\n", "\n"), "```sql\n")
	require.True(t, found)
	query, _, found := strings.Cut(rest, "```")
	require.True(t, found)
	require.True(t, strings.HasPrefix(query, "SELECT job_type,"), "the first query must be the count")

	ctx := context.Background()
	tx, err := openWorkerTestPool(t).Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `DELETE FROM giki_wallet.jobs`)
	require.NoError(t, err)
	for _, job := range []struct {
		jobType, status string
		age             time.Duration
		retries         int
	}{
		{"RECENT", "PROCESSING", staleJobAfter - time.Minute, 0},
		{"STALE", "PROCESSING", staleJobAfter + time.Minute, 0},
		{"LAST_RETRY", "PROCESSING", staleJobAfter + time.Minute, 2},
		{"NO_RETRIES", "PROCESSING", staleJobAfter + time.Minute, 3},
		{"WAITING", "PENDING", 24 * time.Hour, 0},
	} {
		_, err := tx.Exec(ctx, `
			INSERT INTO giki_wallet.jobs (job_type, payload, status, retry_count, max_retries, updated_at)
			VALUES ($1, '{}', $2, $3, 3, clock_timestamp() - $4::interval)`,
			job.jobType, job.status, job.retries, job.age)
		require.NoError(t, err)
	}

	counted := map[string]string{}
	rows, err := tx.Query(ctx, query)
	require.NoError(t, err)
	var jobType string
	var runAgain, failed int
	var oldest, newest time.Time
	_, err = pgx.ForEachRow(rows, []any{&jobType, &runAgain, &failed, &oldest, &newest}, func() error {
		require.Equal(t, 1, runAgain+failed, jobType)
		counted[jobType] = "PENDING"
		if failed == 1 {
			counted[jobType] = "FAILED"
		}
		return nil
	})
	require.NoError(t, err)

	recovered := map[string]string{}
	jobs, err := workerdb.New(tx).RecoverStaleJobs(ctx, int32(staleJobAfter/time.Second))
	require.NoError(t, err)
	for _, job := range jobs {
		recovered[job.JobType] = job.Status
	}
	require.Equal(t, map[string]string{"STALE": "PENDING", "LAST_RETRY": "PENDING", "NO_RETRIES": "FAILED"}, recovered)
	require.Equal(t, recovered, counted)
}

func TestStaleThresholdExceedsTimeLimits(t *testing.T) {
	for _, jobType := range queueJobTypes {
		limit := jobTimeLimit(jobType)
		require.Positive(t, limit)
		require.GreaterOrEqual(t, staleJobAfter, limit+2*jobQueryTimeout+time.Minute, jobType)
	}
}

// fakeMicrosoft answers all sign-in and mail requests, so no email can leave the test.
type fakeMicrosoft struct {
	sent atomic.Int32
	hang bool
}

func (f *fakeMicrosoft) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusOK, `{"access_token":"test","expires_in":3600}`
	if strings.HasSuffix(req.URL.Path, "/sendMail") {
		f.sent.Add(1)
		if f.hang {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		status, body = http.StatusAccepted, ""
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func newMailTestWorker(t *testing.T, pool *pgxpool.Pool, server *fakeMicrosoft) *JobWorker {
	t.Helper()
	original := http.DefaultTransport
	http.DefaultTransport = server // the mailer has no transport of its own
	t.Cleanup(func() { http.DefaultTransport = original })
	return NewWorker(pool, mailer.NewGraphSender("id", "tenant", "secret", "sender@example.test"))
}

const testEmail = `{"email":"student@example.test"}`

func TestHungEmailStopsAtItsTimeLimitAndIsRetried(t *testing.T) {
	pool := openWorkerTestPool(t)
	server := &fakeMicrosoft{hang: true}
	w := newMailTestWorker(t, pool, server)
	w.timeLimit = func(string) time.Duration { return 200 * time.Millisecond }
	id := addJob(t, pool, "SEND_EMPLOYEE_WAIT_EMAIL", testEmail)

	start := time.Now()
	w.processNextJob(context.Background())
	require.Less(t, time.Since(start), 5*time.Second)
	job := readJob(t, pool, id)
	require.Equal(t, "PENDING", job.Status)
	require.EqualValues(t, 1, job.RetryCount)
	require.Contains(t, job.LastError.String, errJobTimeLimit.Error())
	require.EqualValues(t, 1, server.sent.Load())
}

// Known limit: Microsoft has no idempotency key, so an email whose worker died between the
// send and the save is sent again. This documents it, see ROLLOUT.md.
func TestEmailIsSentAgainIfItsWorkerDiedBeforeSaving(t *testing.T) {
	pool := openWorkerTestPool(t)
	server := &fakeMicrosoft{}
	w := newMailTestWorker(t, pool, server)
	id := addJob(t, pool, "SEND_EMPLOYEE_WAIT_EMAIL", testEmail)

	job := claim(t, w, id)
	require.NoError(t, w.runJob(job))
	ageClaim(t, pool, job, staleAge)
	w.recoverStaleJobs(context.Background())

	makeDue(t, pool, id)
	w.processNextJob(context.Background())
	require.Equal(t, "COMPLETED", readJob(t, pool, id).Status)
	require.EqualValues(t, 2, server.sent.Load())
}

func TestPruneFailedJobsKeepsRecentOnes(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	recent, old := addJob(t, pool, "TEST", "{}"), addJob(t, pool, "TEST", "{}")
	_, err := pool.Exec(ctx, `
		UPDATE giki_wallet.jobs SET status = 'FAILED',
			updated_at = NOW() - CASE WHEN id = $1 THEN INTERVAL '6 days' ELSE INTERVAL '8 days' END
		WHERE id IN ($1, $2)`, recent, old)
	require.NoError(t, err)
	require.NoError(t, workerdb.New(pool).PruneFailedJobs(ctx))

	var left []uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(id) FROM giki_wallet.jobs WHERE id IN ($1, $2)`, recent, old).Scan(&left))
	require.Equal(t, []uuid.UUID{recent}, left)
}
