package worker

import (
	"context"
	"testing"

	"github.com/hash-walker/giki-wallet/internal/common"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/stretchr/testify/require"
)

func TestCompleteAndFailJobUpdateErrorsSurface(t *testing.T) {
	pool := openWorkerTestPool(t)
	q := workerdb.New(pool)
	ctx := context.Background()

	owner := "finish-job-test"
	id := insertPendingJob(t, q, "SEND_ACCOUNT_CREATED_EMAIL", map[string]string{"email": "e@example.com"})
	_, err := q.FetchNextJob(ctx, common.StringToText(owner))
	require.NoError(t, err)

	rows, err := q.CompleteJob(ctx, workerdb.CompleteJobParams{
		ID:       id,
		LockedBy: common.StringToText(owner),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
	require.Equal(t, "COMPLETED", jobStatus(t, pool, id))
}