package payment

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/stretchr/testify/require"
)

// A worker credits the wallet but dies before it saves the job, so the job runs again.
func TestRepeatedRecheckJobCreditsOnce(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
	svc := newPaymentTestService(t, pool)
	svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}
	jobs := workerdb.New(pool)
	require.Contains(t, svc.StalePendingRefNos(ctx), ref)

	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.jobs (job_type, payload) VALUES ('RECONCILE_PAYMENT', jsonb_build_object('txn_ref_no', $1::text, 'attempt', 1))
		RETURNING id`, ref).Scan(&id))
	defer func() {
		_, err := pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE id = $1`, id)
		require.NoError(t, err)
	}()
	claim := func() workerdb.GikiWalletJob {
		t.Helper()
		_, err := pool.Exec(ctx, `UPDATE giki_wallet.jobs SET run_at = 'epoch' WHERE id = $1`, id)
		require.NoError(t, err)
		job, err := jobs.FetchNextJob(ctx)
		require.NoError(t, err)
		require.Equal(t, id, job.ID)
		return job
	}

	first := claim()
	require.NotContains(t, svc.StalePendingRefNos(ctx), ref, "no second job while one is running")
	require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
	require.NoError(t, pool.QueryRow(ctx, `UPDATE giki_wallet.jobs SET updated_at = NOW() - INTERVAL '1 hour'
		WHERE id = $1 RETURNING updated_at`, id).Scan(&first.UpdatedAt))
	_, err := jobs.RecoverStaleJobs(ctx, 300)
	require.NoError(t, err)

	second := claim()
	require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
	requireCreditedOnce(t, pool, svc, userID, ref)
	for job, want := range map[time.Time]int64{first.UpdatedAt: 0, second.UpdatedAt: 1} {
		rows, err := jobs.CompleteJob(ctx, workerdb.CompleteJobParams{ID: id, ClaimedAt: job})
		require.NoError(t, err)
		require.Equal(t, want, rows)
	}
}
