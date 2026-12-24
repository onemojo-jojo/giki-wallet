package payment

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// Runs in a transaction that is rolled back, on emptied tables, so counts are exact.
func TestPaymentStateFromDatabase(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `DELETE FROM giki_wallet.gateway_transactions`)
	require.NoError(t, err)

	newUser := func() uuid.UUID {
		return insertPaymentTestUser(t, ctx, tx, strings.ReplaceAll(uuid.New().String(), "-", "")[:24])
	}
	add := func(user uuid.UUID, method, status, code string, age time.Duration) string {
		ref := "TXN-" + uuid.New().String()
		_, err := tx.Exec(ctx, `
			INSERT INTO giki_wallet.gateway_transactions
				(user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, status, amount, gateway_status_code, created_at, updated_at)
			VALUES ($1, $2, 'bill', $3, $4, $5, 100, NULLIF($6, ''), NOW() - $7::interval, NOW() - $7::interval)`,
			user, uuid.New(), ref, method, status, code, age)
		require.NoError(t, err)
		return ref
	}
	deposit := func(ref string) {
		_, err := tx.Exec(ctx, `INSERT INTO giki_wallet.transactions(type, reference_id) VALUES ('JAZZCASH_DEPOSIT', $1)`, ref)
		require.NoError(t, err)
	}

	state, err := readPaymentState(ctx, tx)
	require.NoError(t, err)
	require.Zero(t, state.methods[PaymentMethodMWallet].lastSuccess)
	require.Zero(t, state.methods[PaymentMethodMWallet].usersSinceLastSuccess)

	// Before the outage.
	add(newUser(), "MWALLET", "FAILED", "101", 6*time.Hour)
	deposit(add(newUser(), "MWALLET", "SUCCESS", "000", 5*time.Hour))
	// Since then: two users without a result (one tried twice), one rejected by JazzCash.
	twice := newUser()
	add(twice, "MWALLET", "PENDING", "", 2*time.Hour)
	add(twice, "MWALLET", "PENDING", "", 90*time.Minute)
	add(newUser(), "MWALLET", "UNKNOWN", "", 30*time.Minute)
	add(newUser(), "MWALLET", "FAILED", "101", 20*time.Minute)
	// Not signs of an outage: an ordinary decline, and a payment that just started.
	add(newUser(), "MWALLET", "FAILED", "004", 20*time.Minute)
	add(newUser(), "MWALLET", "PENDING", "", time.Minute)
	// Cards are counted separately. One was never finished.
	add(newUser(), "CARD", "PENDING", "STALE_REVIEW", 72*time.Hour)
	// Integrity problems.
	add(newUser(), "CARD", "PENDING", "PAID_CREDIT_PENDING", 4*time.Hour)
	add(newUser(), "CARD", "SUCCESS", "121", 4*time.Hour)
	deposit(add(newUser(), "CARD", "FAILED", "004", 5*time.Hour))
	locked := add(newUser(), "CARD", "PENDING", "", 6*time.Hour)
	_, err = tx.Exec(ctx, `UPDATE giki_wallet.gateway_transactions SET is_polling = TRUE WHERE txn_ref_no = $1`, locked)
	require.NoError(t, err)

	state, err = readPaymentState(ctx, tx)
	require.NoError(t, err)
	wallet, card := state.methods[PaymentMethodMWallet], state.methods[PaymentMethodCard]
	require.InDelta(t, time.Now().Add(-5*time.Hour).Unix(), wallet.lastSuccess, 60)
	require.Equal(t, 3.0, wallet.usersSinceLastSuccess)
	require.Equal(t, map[string]float64{"under_10m": 1, "10m_to_24h": 3, "over_24h": 0}, wallet.pending)
	require.Equal(t, map[string]float64{"PENDING": 1, "SUCCESS": 0, "FAILED": 2, "UNKNOWN": 1}, wallet.started)
	require.Equal(t, map[string]float64{"under_10m": 0, "10m_to_24h": 1, "over_24h": 1}, card.pending)
	require.Zero(t, card.usersSinceLastSuccess)
	require.Equal(t, 1.0, state.creditPending)
	require.Equal(t, 1.0, state.successNoDeposit)
	require.Equal(t, 1.0, state.creditedNotSuccess)
	require.Equal(t, 1.0, state.abandonedPollLocks)
}

// A blocked query must end quickly, leave the request pool alone and keep the old refresh time.
func TestStateMetricsCannotHoldUpPayments(t *testing.T) {
	pool := openPaymentTestPool(t)
	ctx := context.Background()
	config := pool.Config().ConnConfig
	require.NoError(t, monitoring.ReadState(ctx, config, refreshStateMetrics))

	lock, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback(ctx) }()
	_, err = lock.Exec(ctx, `LOCK TABLE giki_wallet.gateway_transactions IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)

	acquired := pool.Stat().AcquireCount()
	start := time.Now()
	require.Error(t, monitoring.ReadState(ctx, config, refreshStateMetrics))
	require.Less(t, time.Since(start), 5*time.Second)
	require.Equal(t, acquired, pool.Stat().AcquireCount())
}

func TestStateMetricsAreReadOnly(t *testing.T) {
	pool := openPaymentTestPool(t)
	tx, err := pool.BeginTx(context.Background(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = readPaymentState(context.Background(), tx)
	require.NoError(t, err)
}
