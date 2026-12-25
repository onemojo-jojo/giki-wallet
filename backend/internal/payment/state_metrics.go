package payment

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

const (
	stateMetricsInterval = time.Minute
	stateMetricsTimeout  = 15 * time.Second
)

// Payment state as recorded in the database. FAILED or PENDING here never proves that
// JazzCash did not charge the customer: only its settlement report can show that.
var (
	stateTopUps = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_payment_topups_last_hour",
		Help: "Top-ups started in the last hour, by their current status.",
	}, []string{"method", "status"})
	stateLastSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_payment_last_success_timestamp_seconds",
		Help: "Start time of the newest successful top-up in the last 90 days, or 0.",
	}, []string{"method"})
	stateUsersSinceSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_payment_users_since_last_success",
		Help: "Users whose top-up started after the newest success and at least 10 minutes ago, without success or an ordinary decline.",
	}, []string{"method"})
	statePending = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_payment_pending",
		Help: "Top-ups without a final result, by age.",
	}, []string{"method", "age"})
	stateUncredited = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_payment_uncredited",
		Help: "Payments JazzCash confirmed that have no wallet deposit.",
	}, []string{"kind"})
	stateCreditedNotSuccess = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_payment_credited_not_success",
		Help: "Top-ups of the last 90 days with a wallet deposit but no SUCCESS status.",
	})
	stateAbandonedPolls = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_payment_polling_locks_abandoned",
		Help: "Unresolved top-ups whose poller stopped without releasing its lock.",
	})
	stateRefreshed = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_payment_state_refresh_timestamp_seconds",
		Help: "Last time the payment state metrics were read from the database.",
	})
)

// StateCollectors returns the payment state metrics for registration.
func StateCollectors() []prometheus.Collector {
	return []prometheus.Collector{stateTopUps, stateLastSuccess, stateUsersSinceSuccess, statePending,
		stateUncredited, stateCreditedNotSuccess, stateAbandonedPolls, stateRefreshed}
}

// RunStateMetrics refreshes the metrics every minute until ctx ends. Each refresh opens
// one connection of its own, so a slow query cannot take connections from requests. If a
// refresh fails, the old values stay and the refresh time shows their age.
func RunStateMetrics(ctx context.Context, databaseURL string) {
	// Not pgx.ParseConfig: it would send pool settings in the URL to the server.
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		log.Printf("PAYMENT METRICS: disabled, the database URL is invalid")
		return
	}
	config := poolConfig.ConnConfig
	config.RuntimeParams["application_name"] = "giki-payment-metrics"
	ticker := time.NewTicker(stateMetricsInterval)
	defer ticker.Stop()
	for {
		if err := refreshStateMetrics(ctx, config); err != nil {
			log.Printf("PAYMENT METRICS: refresh failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func refreshStateMetrics(ctx context.Context, config *pgx.ConnConfig) error {
	ctx, cancel := context.WithTimeout(ctx, stateMetricsTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// Limits a query on the server too, in case this process stops waiting for it.
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '5s'; SET LOCAL lock_timeout = '1s'`); err != nil {
		return err
	}
	state, err := readPaymentState(ctx, tx)
	if err != nil {
		return err
	}
	state.publish()
	return nil
}

type methodState struct {
	started               map[string]float64 // by status
	pending               map[string]float64 // by age
	lastSuccess           float64
	usersSinceLastSuccess float64
}

type paymentState struct {
	methods            map[PaymentMethod]*methodState
	creditPending      float64
	successNoDeposit   float64
	creditedNotSuccess float64
	abandonedPollLocks float64
}

const (
	topUpsLastHourSQL = `
SELECT payment_method, status::text, count(*)
FROM giki_wallet.gateway_transactions
WHERE created_at > NOW() - INTERVAL '1 hour'
GROUP BY 1, 2`

	// Card top-ups that nobody finished also stay pending, so only their age tells them apart.
	pendingSQL = `
SELECT payment_method,
       CASE WHEN created_at > NOW() - INTERVAL '10 minutes' THEN 'under_10m'
            WHEN created_at > NOW() - INTERVAL '24 hours' THEN '10m_to_24h'
            ELSE 'over_24h' END,
       count(*)
FROM giki_wallet.gateway_transactions
WHERE status IN ('PENDING', 'UNKNOWN')
  AND gateway_status_code IS DISTINCT FROM 'PAID_CREDIT_PENDING'
GROUP BY 1, 2`

	lastSuccessSQL = `
SELECT COALESCE(EXTRACT(EPOCH FROM last.at), 0)::float8,
       (SELECT count(DISTINCT user_id)
        FROM giki_wallet.gateway_transactions
        WHERE payment_method = $1
          AND created_at > COALESCE(last.at, NOW() - INTERVAL '90 days')
          AND created_at < NOW() - INTERVAL '10 minutes'
          AND (gateway_status_code IS NULL OR gateway_status_code <> ALL($2::text[])))
FROM (SELECT max(created_at) AS at
      FROM giki_wallet.gateway_transactions
      WHERE payment_method = $1
        AND created_at > NOW() - INTERVAL '90 days'
        AND (status = 'SUCCESS' OR gateway_status_code = 'PAID_CREDIT_PENDING')) last`

	// The 90 days match the sweep that recovers SUCCESS rows without a deposit.
	integritySQL = `
SELECT
  (SELECT count(*) FROM giki_wallet.gateway_transactions
   WHERE status IN ('PENDING', 'UNKNOWN') AND gateway_status_code = 'PAID_CREDIT_PENDING'),
  (SELECT count(*) FROM giki_wallet.gateway_transactions gt
   WHERE gt.status = 'SUCCESS' AND gt.created_at > NOW() - INTERVAL '90 days'
     AND NOT EXISTS (SELECT 1 FROM giki_wallet.transactions t
                     WHERE t.type = 'JAZZCASH_DEPOSIT' AND t.reference_id = gt.txn_ref_no)),
  (SELECT count(*) FROM giki_wallet.gateway_transactions gt
   WHERE gt.status <> 'SUCCESS' AND gt.created_at > NOW() - INTERVAL '90 days'
     AND EXISTS (SELECT 1 FROM giki_wallet.transactions t
                 WHERE t.type = 'JAZZCASH_DEPOSIT' AND t.reference_id = gt.txn_ref_no)),
  (SELECT count(*) FROM giki_wallet.gateway_transactions
   WHERE is_polling AND status IN ('PENDING', 'UNKNOWN')
     AND updated_at < clock_timestamp() - make_interval(secs => $1::int))`
)

func readPaymentState(ctx context.Context, tx pgx.Tx) (*paymentState, error) {
	state := &paymentState{methods: map[PaymentMethod]*methodState{}}
	for _, method := range []PaymentMethod{PaymentMethodMWallet, PaymentMethodCard} {
		// Every label value is listed here, so an unexpected one in the database is ignored.
		m := &methodState{
			started: map[string]float64{"PENDING": 0, "SUCCESS": 0, "FAILED": 0, "UNKNOWN": 0},
			pending: map[string]float64{"under_10m": 0, "10m_to_24h": 0, "over_24h": 0},
		}
		if err := tx.QueryRow(ctx, lastSuccessSQL, string(method), gateway.CustomerDeclineCodes()).
			Scan(&m.lastSuccess, &m.usersSinceLastSuccess); err != nil {
			return nil, fmt.Errorf("last success: %w", err)
		}
		state.methods[method] = m
	}
	count := func(name, sql string, target func(*methodState) map[string]float64) error {
		rows, err := tx.Query(ctx, sql)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var method, label string
		var n float64
		_, err = pgx.ForEachRow(rows, []any{&method, &label, &n}, func() error {
			if m := state.methods[PaymentMethod(method)]; m != nil {
				if _, known := target(m)[label]; known {
					target(m)[label] = n
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	if err := count("top-ups", topUpsLastHourSQL, func(m *methodState) map[string]float64 { return m.started }); err != nil {
		return nil, err
	}
	if err := count("pending", pendingSQL, func(m *methodState) map[string]float64 { return m.pending }); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, integritySQL, pollingLeaseSeconds).Scan(
		&state.creditPending, &state.successNoDeposit, &state.creditedNotSuccess, &state.abandonedPollLocks); err != nil {
		return nil, fmt.Errorf("integrity: %w", err)
	}
	return state, nil
}

func (s *paymentState) publish() {
	for method, m := range s.methods {
		for status, n := range m.started {
			stateTopUps.WithLabelValues(string(method), status).Set(n)
		}
		for age, n := range m.pending {
			statePending.WithLabelValues(string(method), age).Set(n)
		}
		stateLastSuccess.WithLabelValues(string(method)).Set(m.lastSuccess)
		stateUsersSinceSuccess.WithLabelValues(string(method)).Set(m.usersSinceLastSuccess)
	}
	stateUncredited.WithLabelValues("credit_pending").Set(s.creditPending)
	stateUncredited.WithLabelValues("success_without_deposit").Set(s.successNoDeposit)
	stateCreditedNotSuccess.Set(s.creditedNotSuccess)
	stateAbandonedPolls.Set(s.abandonedPollLocks)
	stateRefreshed.SetToCurrentTime()
}
