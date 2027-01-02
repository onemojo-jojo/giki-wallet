package payment

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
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
	// Failures by reason, from before the last success so that the outage counts stay the same.
	for _, code := range []string{"118", "999", "RECONCILIATION_EXHAUSTED", ""} {
		add(newUser(), "MWALLET", "FAILED", code, 7*time.Hour)
	}
	add(newUser(), "MWALLET", "FAILED", "AUTO_FAILED", 25*time.Hour) // too old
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
	require.Equal(t, map[string]float64{"declined": 1, "credentials": 2, "maintenance": 1, "provider_error": 1, "unverified": 2}, wallet.failed)
	require.Equal(t, map[string]float64{"declined": 1, "credentials": 0, "maintenance": 0, "provider_error": 0, "unverified": 0}, card.failed)
	require.Zero(t, card.usersSinceLastSuccess)
	require.Equal(t, 1.0, state.creditPending)
	require.Equal(t, 1.0, state.successNoDeposit)
	require.Equal(t, 1.0, state.creditedNotSuccess)
	require.Equal(t, 1.0, state.abandonedPollLocks)
}

// recheckCounts reads the counter through a registry, as Prometheus does.
func recheckCounts(t *testing.T) map[string]float64 {
	t.Helper()
	registry := prometheus.NewRegistry()
	registry.MustRegister(rechecks)
	families, err := registry.Gather()
	require.NoError(t, err)
	counts := map[string]float64{}
	for _, metric := range families[0].GetMetric() {
		counts[metric.GetLabel()[0].GetValue()] = metric.GetCounter().GetValue()
	}
	return counts
}

func TestRechecksAreCountedByResult(t *testing.T) {
	pool := openPaymentTestPool(t)
	for want, gw := range map[string]scriptedGateway{
		recheckSuccess:      {status: gateway.StatusSuccess, code: "000"},
		recheckFailed:       {status: gateway.StatusFailed, code: "004"},
		recheckUndecided:    {status: gateway.StatusPending, code: "157"},
		recheckGatewayError: {err: errors.New("timeout")},
		recheckError:        {status: gateway.StatusSuccess, code: "000"},
	} {
		t.Run(want, func(t *testing.T) {
			ctx := context.Background()
			_, ref := seedPayment(t, pool, "PENDING", 10*time.Minute)
			svc := newPaymentTestService(t, pool)
			svc.gatewayClient = gw
			if want == recheckError {
				svc.creditWalletHook = func(context.Context, pgx.Tx, uuid.UUID, int64, string) error {
					return errors.New("simulated credit failure")
				}
			}
			counts := recheckCounts(t)
			require.NoError(t, svc.ReconcileTransaction(ctx, ref, 3))
			counts[want]++
			require.Equal(t, counts, recheckCounts(t))

			// A finished payment is not checked again. An unpaid credit retries without asking JazzCash.
			if want == recheckSuccess || want == recheckFailed {
				require.NoError(t, svc.ReconcileTransaction(ctx, ref, 1))
				require.Equal(t, counts, recheckCounts(t))
			}
		})
	}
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
