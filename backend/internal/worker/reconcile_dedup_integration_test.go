package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/payment_db"
	"github.com/stretchr/testify/require"
)

func TestGetStalePendingTransactionsSkipsProcessingReconcileJob(t *testing.T) {
	pool := openWorkerTestPool(t)
	ctx := context.Background()
	txnRef := "TST-" + uuid.NewString()[:8]
	userID := uuid.New()
	phoneDigits := strings.ReplaceAll(uuid.NewString(), "-", "")
	phone := "3" + phoneDigits[:10]
	email := txnRef + "@example.com"

	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM giki_wallet.gateway_transactions WHERE user_id = $1`, userID)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM giki_wallet.users WHERE id = $1`, userID)
	})

	_, err := pool.Exec(ctx, `
		INSERT INTO giki_wallet.users (id, name, email, phone_number, auth_provider, password_hash, password_algo, is_active, is_verified, user_type)
		VALUES ($1, 'Dedup Test', $2, $3, 'LOCAL', 'hash', 'bcrypt', true, true, 'STUDENT')`,
		userID, email, phone)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO giki_wallet.gateway_transactions
			(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount, is_polling, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'CARD', 'PENDING', 100, FALSE, NOW() - INTERVAL '10 minutes', NOW())`,
		userID, uuid.New(), "bill-"+txnRef, txnRef)
	require.NoError(t, err)

	payload := `{"txn_ref_no":"` + txnRef + `","attempt":1}`
	_, err = pool.Exec(ctx, `
		INSERT INTO giki_wallet.jobs (job_type, payload, status, run_at, locked_by, locked_until)
		VALUES ('RECONCILE_PAYMENT', $1::jsonb, 'PROCESSING', NOW(), 'dedup-test', NOW() + INTERVAL '2 minutes')`,
		payload)
	require.NoError(t, err)

	q := payment_db.New(pool)
	stale, err := q.GetStalePendingTransactions(ctx)
	require.NoError(t, err)

	for _, row := range stale {
		require.NotEqual(t, txnRef, row.TxnRefNo, "transaction with in-flight reconcile job must be excluded")
	}
}