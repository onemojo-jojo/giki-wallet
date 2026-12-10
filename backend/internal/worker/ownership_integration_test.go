package worker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/stretchr/testify/require"
)

func createReadyJob(t *testing.T, q *workerdb.Queries, emailPrefix string) uuid.UUID {
	t.Helper()
	id, err := q.CreateJob(context.Background(), workerdb.CreateJobParams{
		JobType: "SEND_ACCOUNT_CREATED_EMAIL",
		Payload: []byte(`{"email":"` + emailPrefix + uuid.NewString() + `@example.com"}`),
		RunAt:   time.Now().Add(-48 * time.Hour),
	})
	require.NoError(t, err)
	return id
}

func TestOldWorkerCannotCompleteAfterReclaim(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	ownerA := "worker-a-" + uuid.NewString()
	ownerB := "worker-b-" + uuid.NewString()

	id := createReadyJob(t, q, "complete-reclaim-")
	job, err := q.FetchNextJob(context.Background(), common.StringToText(ownerA))
	require.NoError(t, err)
	require.Equal(t, id, job.ID)

	_, err = pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs SET locked_until = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)
	reclaimed, err := q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)
	require.Contains(t, reclaimed, id)

	claimed, err := q.FetchNextJob(context.Background(), common.StringToText(ownerB))
	require.NoError(t, err)
	require.Equal(t, id, claimed.ID)

	rows, err := q.CompleteJob(context.Background(), workerdb.CompleteJobParams{
		ID:       id,
		LockedBy: common.StringToText(ownerA),
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), rows)
	require.Equal(t, "PROCESSING", jobStatus(t, pool, id))

	rows, err = q.CompleteJob(context.Background(), workerdb.CompleteJobParams{
		ID:       id,
		LockedBy: common.StringToText(ownerB),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
	require.Equal(t, "COMPLETED", jobStatus(t, pool, id))
}

func TestOldWorkerCannotFailAfterReclaim(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	ownerA := "worker-a-" + uuid.NewString()
	ownerB := "worker-b-" + uuid.NewString()

	id := createReadyJob(t, q, "fail-reclaim-")
	_ = fetchNextJobExpectID(t, q, ownerA, id)

	_, err := pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs SET locked_until = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)
	_, err = q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)

	_ = fetchNextJobExpectID(t, q, ownerB, id)

	rows, err := q.FailJob(context.Background(), workerdb.FailJobParams{
		ID:        id,
		LockedBy:  common.StringToText(ownerA),
		LastError: common.StringToText("stale failure"),
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), rows)
	require.Equal(t, "PROCESSING", jobStatus(t, pool, id))
}

func TestOldWorkerCannotRenewAfterReclaim(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	ownerA := "worker-a-" + uuid.NewString()
	ownerB := "worker-b-" + uuid.NewString()

	id := createReadyJob(t, q, "renew-reclaim-")
	_ = fetchNextJobExpectID(t, q, ownerA, id)

	_, err := pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs SET locked_until = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)
	_, err = q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)

	_ = fetchNextJobExpectID(t, q, ownerB, id)

	rows, err := q.RenewJobLease(context.Background(), workerdb.RenewJobLeaseParams{
		ID:       id,
		LockedBy: common.StringToText(ownerA),
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), rows)
}

func TestLeaseRecoveryAfterWorkerGone(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	deadOwner := "dead-worker-" + uuid.NewString()
	id := createReadyJob(t, q, "recovery-")
	_ = fetchNextJobExpectID(t, q, deadOwner, id)

	_, err := pool.Exec(context.Background(), `
		UPDATE giki_wallet.jobs SET locked_until = NOW() - INTERVAL '1 minute' WHERE id = $1`, id)
	require.NoError(t, err)

	reclaimed, err := q.ReclaimStaleProcessingJobs(context.Background())
	require.NoError(t, err)
	require.Contains(t, reclaimed, id)
	require.Equal(t, "PENDING", jobStatus(t, pool, id))
}

func TestTwoWorkersCannotOwnSameJobConcurrently(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)

	id := createReadyJob(t, q, "dual-owner-")

	_ = fetchNextJobExpectID(t, q, "owner-one", id)

	rows, err := q.CompleteJob(context.Background(), workerdb.CompleteJobParams{
		ID:       id,
		LockedBy: common.StringToText("owner-two"),
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), rows)
}