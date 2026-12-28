package worker

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	workerdb "github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Runs in a transaction that is rolled back, on emptied tables, so values are exact.
func TestOverdueTasksFromDatabase(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	userID := insertRefreshTokenTestUser(t, ctx, pool)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := tx.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	overdue := func(task string) time.Duration {
		t.Helper()
		all, err := readOverdueTasks(ctx, tx)
		require.NoError(t, err)
		require.Len(t, all, 6)
		return time.Duration(all[task] * float64(time.Second)).Round(time.Second)
	}
	exec(`DELETE FROM giki_wallet.jobs`)
	exec(`DELETE FROM giki_wallet.gateway_transactions`)
	exec(`DELETE FROM giki_wallet.access_tokens`)
	exec(`DELETE FROM giki_wallet.refresh_tokens`)
	exec(`UPDATE giki_transport.trip SET status = 'CLOSED'`)
	for task := range overdueTaskSQL {
		require.Zero(t, overdue(task), task)
	}
	q := workerdb.New(tx)

	// Trips. Booking opens 60 and closes 10 minutes before departure.
	var trip uuid.UUID
	require.NoError(t, tx.QueryRow(ctx, `
		WITH stop AS (INSERT INTO giki_transport.stops (address) VALUES ('Overdue ' || gen_random_uuid()) RETURNING id),
		     route AS (INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id)
		               SELECT 'Overdue ' || gen_random_uuid(), id, id FROM stop RETURNING id)
		INSERT INTO giki_transport.trip (route_id, departure_time, booking_open_offset_minutes,
			booking_close_offset_minutes, direction, bus_type, total_capacity, available_seats, status)
		SELECT id, NOW() + INTERVAL '2 hours', 60, 10, 'OUTBOUND', 'STUDENT', 10, 10, 'SCHEDULED' FROM route
		RETURNING id`).Scan(&trip))
	require.Zero(t, overdue("open_trips"))
	exec(`UPDATE giki_transport.trip SET departure_time = NOW() + INTERVAL '40 minutes' WHERE id = $1`, trip)
	require.Equal(t, 20*time.Minute, overdue("open_trips"))
	require.NoError(t, q.AutoOpenTrips(ctx))
	require.Zero(t, overdue("open_trips"))
	require.Zero(t, overdue("close_trips"))
	exec(`UPDATE giki_transport.trip SET departure_time = NOW() WHERE id = $1`, trip)
	require.Equal(t, 10*time.Minute, overdue("close_trips"))
	require.NoError(t, q.AutoCloseTrips(ctx))
	require.Zero(t, overdue("close_trips"))

	// Clean-up.
	exec(`INSERT INTO giki_wallet.jobs (job_type, payload, status, updated_at) VALUES ('X', '{}', 'COMPLETED', NOW() - INTERVAL '7 days 2 hours')`)
	require.Equal(t, 2*time.Hour, overdue("prune_jobs"))
	require.NoError(t, q.PruneCompletedJobs(ctx))
	require.Zero(t, overdue("prune_jobs"))
	exec(`INSERT INTO giki_wallet.jobs (job_type, payload, status, updated_at) VALUES ('X', '{}', 'FAILED', NOW() - INTERVAL '7 days 3 hours')`)
	require.Equal(t, 3*time.Hour, overdue("prune_jobs"))
	require.NoError(t, q.PruneFailedJobs(ctx))
	require.Zero(t, overdue("prune_jobs"))
	exec(`INSERT INTO giki_wallet.refresh_tokens (token_hash, user_id, expires_at) VALUES (gen_random_uuid()::text, $1, NOW() - INTERVAL '25 hours')`, userID)
	require.Equal(t, time.Hour, overdue("prune_refresh_tokens"))
	require.NoError(t, q.PruneExpiredRefreshTokens(ctx))
	require.Zero(t, overdue("prune_refresh_tokens"))
	exec(`INSERT INTO giki_wallet.access_tokens (token_hash, user_id, type, expires_at) VALUES (gen_random_uuid()::text, $1, 'PASSWORD_RESET', NOW() - INTERVAL '27 hours')`, userID)
	require.Equal(t, 3*time.Hour, overdue("prune_access_tokens"))
	require.NoError(t, q.PruneExpiredTokens(ctx))
	require.Zero(t, overdue("prune_access_tokens"))

	// Payment rechecks.
	payment := func(age time.Duration) string {
		t.Helper()
		ref := "TXN-" + uuid.NewString()
		exec(`INSERT INTO giki_wallet.gateway_transactions
			(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount, created_at, updated_at)
			VALUES ($1, $2, 'bill', $3, 'MWALLET', 'PENDING', 100, NOW() - $4::interval, NOW() - $4::interval)`,
			userID, uuid.New(), ref, age)
		return ref
	}
	recheck := func(ref, status string, created, updated time.Duration) {
		t.Helper()
		exec(`INSERT INTO giki_wallet.jobs (job_type, payload, status, created_at, updated_at)
			VALUES ('RECONCILE_PAYMENT', jsonb_build_object('txn_ref_no', $1::text), $2, NOW() - $3::interval, NOW() - $4::interval)`,
			ref, status, created, updated)
	}
	payment(2 * time.Minute)
	require.Zero(t, overdue("payment_sweep"), "too new")
	ref := payment(33 * time.Minute)
	require.Equal(t, 30*time.Minute, overdue("payment_sweep"))
	exec(`UPDATE giki_wallet.gateway_transactions SET is_polling = TRUE, updated_at = NOW() WHERE txn_ref_no = $1`, ref)
	require.Zero(t, overdue("payment_sweep"), "being polled")
	exec(`UPDATE giki_wallet.gateway_transactions SET updated_at = NOW() - INTERVAL '15 minutes' WHERE txn_ref_no = $1`, ref)
	require.Equal(t, 12*time.Minute+30*time.Second, overdue("payment_sweep"), "abandoned lock")
	recheck(ref, "COMPLETED", 20*time.Minute, 2*time.Minute)
	require.Equal(t, 2*time.Minute, overdue("payment_sweep"), "since its last recheck")
	recheck(ref, "PENDING", time.Minute, time.Minute)
	require.Zero(t, overdue("payment_sweep"), "recheck is queued")
	exec(`UPDATE giki_wallet.jobs SET status = 'PROCESSING' WHERE status = 'PENDING' AND payload->>'txn_ref_no' = $1`, ref)
	require.Zero(t, overdue("payment_sweep"), "recheck is running")
	old := payment(72 * time.Hour)
	recheck(old, "COMPLETED", 5*time.Hour, 5*time.Hour)
	require.Zero(t, overdue("payment_sweep"), "old payments are checked every 6 hours")
	exec(`UPDATE giki_wallet.jobs SET created_at = NOW() - INTERVAL '7 hours' WHERE payload->>'txn_ref_no' = $1`, old)
	require.Equal(t, time.Hour, overdue("payment_sweep"))
	exec(`UPDATE giki_wallet.gateway_transactions SET status = 'FAILED'`)
	require.Zero(t, overdue("payment_sweep"))
}

func TestOverdueTasksAreReadOnly(t *testing.T) {
	pool := openWorkerTestPool(t)
	tx, err := pool.BeginTx(context.Background(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = readOverdueTasks(context.Background(), tx)
	require.NoError(t, err)
}
