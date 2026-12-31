package payment

import (
	"context"
	"testing"
	"time"

	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	paymentdb "github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func takePollingLock(svc *Service, ref string) (time.Time, error) {
	row, err := svc.q.UpdatePollingStatus(context.Background(), paymentdb.UpdatePollingStatusParams{
		TxnRefNo: ref, LeaseSeconds: pollingLeaseSeconds,
	})
	return row.UpdatedAt, err
}

// ageLock simulates a poller that took the lock and then died or stalled for age.
func ageLock(t *testing.T, pool *pgxpool.Pool, ref string, age time.Duration) time.Time {
	t.Helper()
	var lockedAt time.Time
	require.NoError(t, pool.QueryRow(context.Background(), `UPDATE giki_wallet.gateway_transactions
		SET updated_at = clock_timestamp() - $2::interval WHERE txn_ref_no = $1 RETURNING updated_at`,
		ref, age.String()).Scan(&lockedAt))
	return lockedAt
}

func lockState(t *testing.T, svc *Service, ref string) (bool, time.Time) {
	t.Helper()
	row, err := svc.q.GetTransactionByTxnRefNo(context.Background(), ref)
	require.NoError(t, err)
	return row.IsPolling.Bool, row.UpdatedAt
}

func TestActivePollingLockIsLeftAlone(t *testing.T) {
	pool := openPaymentTestPool(t)
	_, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
	svc := newPaymentTestService(t, pool)

	// The payment itself is old, so only a lock dated at acquisition can look active.
	ageLock(t, pool, ref, 10*time.Minute)
	_, err := takePollingLock(svc, ref)
	require.NoError(t, err)

	// Oldest age a live poller can reach: its last poll may still be crediting the wallet.
	for _, age := range []time.Duration{0, pollingDuration + finalizationTimeout} {
		if age > 0 {
			ageLock(t, pool, ref, age)
		}
		require.NotContains(t, svc.StalePendingRefNos(context.Background()), ref)
		_, err = takePollingLock(svc, ref)
		require.ErrorIs(t, err, pgx.ErrNoRows)
		held, _ := lockState(t, svc, ref)
		require.True(t, held)
	}
}

func TestAbandonedPollingLockIsRecoveredOnce(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	userID, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
	svc := newPaymentTestService(t, pool)
	svc.rateLimiter = NewRateLimiter(1)
	svc.gatewayClient = scriptedGateway{status: gateway.StatusSuccess, code: "000"}

	_, err := takePollingLock(svc, ref)
	require.NoError(t, err)
	ageLock(t, pool, ref, (pollingLeaseSeconds+1)*time.Second)

	require.Contains(t, svc.StalePendingRefNos(ctx), ref)
	require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
	requireCreditedOnce(t, pool, svc, userID, ref)

	// Neither a duplicate job nor the old poller waking up may credit again.
	require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
	require.True(t, svc.pollTransactionOnce(ctx, ref))
	requireCreditedOnce(t, pool, svc, userID, ref)
	held, _ := lockState(t, svc, ref)
	require.False(t, held)
	require.NotContains(t, svc.StalePendingRefNos(ctx), ref)
}

func TestOldPollerCannotClearNewerLock(t *testing.T) {
	pool := openPaymentTestPool(t)
	_, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
	svc := newPaymentTestService(t, pool)

	_, err := takePollingLock(svc, ref)
	require.NoError(t, err)
	oldLock := ageLock(t, pool, ref, (pollingLeaseSeconds+1)*time.Second)
	newLock, err := takePollingLock(svc, ref)
	require.NoError(t, err)

	svc.releasePollingLock(ref, oldLock)
	held, lockedAt := lockState(t, svc, ref)
	require.True(t, held)
	require.True(t, newLock.Equal(lockedAt))

	svc.releasePollingLock(ref, newLock)
	held, _ = lockState(t, svc, ref)
	require.False(t, held)
}

// A FAILED payment can be retried while its first poller still runs.
func TestFailedResultDoesNotAdmitSecondPoller(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	_, ref := seedPayment(t, pool, "PENDING", 0)
	svc := newPaymentTestService(t, pool)

	firstLock, err := takePollingLock(svc, ref)
	require.NoError(t, err)
	_, err = svc.finalizeGatewayStatus(ctx, ref, gateway.StatusFailed, "", "999", "", nil)
	require.NoError(t, err)
	require.Equal(t, "FAILED", gatewayTxnStatus(t, ctx, pool, ref))
	_, err = takePollingLock(svc, ref)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	svc.releasePollingLock(ref, firstLock)
	_, err = takePollingLock(svc, ref)
	require.NoError(t, err)
}

// A status write whose transaction began before the lock was taken must not backdate it.
func TestStatusWriteCannotShortenLock(t *testing.T) {
	for name, write := range map[string]func(context.Context, *paymentdb.Queries, string) (int64, error){
		"status update": func(ctx context.Context, q *paymentdb.Queries, ref string) (int64, error) {
			return q.UpdateGatewayTransactionStatus(ctx, paymentdb.UpdateGatewayTransactionStatusParams{
				Status: paymentdb.CurrentStatusPENDING, TxnRefNo: ref,
			})
		},
		"paid, credit pending": func(ctx context.Context, q *paymentdb.Queries, ref string) (int64, error) {
			return q.MarkGatewayPaidCreditPending(ctx, paymentdb.MarkGatewayPaidCreditPendingParams{TxnRefNo: ref})
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := openPaymentTestPool(t)
			ctx := context.Background()
			_, ref := seedPayment(t, pool, "PENDING", 0)
			svc := newPaymentTestService(t, pool)

			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			_, err = tx.Exec(ctx, `SELECT NOW()`)
			require.NoError(t, err)

			acquiredAt, err := takePollingLock(svc, ref)
			require.NoError(t, err)
			updated, err := write(ctx, svc.q.WithTx(tx), ref)
			require.NoError(t, err)
			require.EqualValues(t, 1, updated)
			require.NoError(t, tx.Commit(ctx))

			held, lockedAt := lockState(t, svc, ref)
			require.True(t, held)
			require.False(t, lockedAt.Before(acquiredAt))
		})
	}
}

func TestPollerReleasesItsLockAfterFailedResult(t *testing.T) {
	pool := openPaymentTestPool(t)
	_, ref := seedPayment(t, pool, "PENDING", 0)
	svc := newPaymentTestService(t, pool)
	svc.rateLimiter = NewRateLimiter(1)
	svc.gatewayClient = scriptedGateway{status: gateway.StatusFailed, code: "999"}

	svc.startPollingForTransaction(ref) // returns after its first 2s tick

	require.Equal(t, "FAILED", gatewayTxnStatus(t, context.Background(), pool, ref))
	held, _ := lockState(t, svc, ref)
	require.False(t, held)
}
