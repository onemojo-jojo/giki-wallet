package payment

import (
	"context"
	"fmt"

	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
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
	stateFailed = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_payment_failed_last_day",
		Help: "Top-ups started in the last 24 hours that are stored as failed, by reason.",
	}, []string{"method", "reason"})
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

// topUpsPaused lets the error rate alert leave out planned refusals, which share their 503
// status with real faults such as a full connection pool.
var topUpsPaused = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "giki_payment_topups_paused_total",
	Help: "Top-ups refused with 503 because an admin paused them during a JazzCash outage.",
})

// Results of a background recheck.
const (
	recheckSuccess      = "success"
	recheckFailed       = "failed"
	recheckUndecided    = "undecided"     // JazzCash answered, but without a final result
	recheckGatewayError = "gateway_error" // no usable answer from JazzCash
	recheckError        = "error"         // the answer could not be saved or credited
)

var rechecks = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "giki_payment_rechecks_total",
	Help: "Background status checks of unfinished top-ups, by result.",
}, []string{"result"})

// Every series starts at zero, so the first result counts as an increase.
func init() {
	for _, result := range []string{recheckSuccess, recheckFailed, recheckUndecided, recheckGatewayError, recheckError} {
		rechecks.WithLabelValues(result)
	}
}

// StateCollectors returns the payment state metrics for registration.
func StateCollectors() []prometheus.Collector {
	return []prometheus.Collector{stateTopUps, stateLastSuccess, stateUsersSinceSuccess, statePending,
		stateFailed, stateUncredited, stateCreditedNotSuccess, stateAbandonedPolls, stateRefreshed, topUpsPaused, rechecks}
}

// RunStateMetrics refreshes the metrics every minute until ctx ends.
func RunStateMetrics(ctx context.Context, databaseURL string) {
	monitoring.RunStateReader(ctx, databaseURL, "payment", refreshStateMetrics)
}

func refreshStateMetrics(ctx context.Context, tx pgx.Tx) error {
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
	failed                map[string]float64 // by reason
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

	failedSQL = `
SELECT payment_method, COALESCE(gateway_status_code, ''), count(*)
FROM giki_wallet.gateway_transactions
WHERE status = 'FAILED' AND created_at > NOW() - INTERVAL '24 hours'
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
			failed:  map[string]float64{},
		}
		for _, reason := range gateway.FailureReasons() {
			m.failed[reason] = 0
		}
		if err := tx.QueryRow(ctx, lastSuccessSQL, string(method), gateway.CustomerDeclineCodes()).
			Scan(&m.lastSuccess, &m.usersSinceLastSuccess); err != nil {
			return nil, fmt.Errorf("last success: %w", err)
		}
		state.methods[method] = m
	}
	// target returns the counts to add to, and the label to add to for a value in the database.
	count := func(name, sql string, target func(m *methodState, value string) (map[string]float64, string)) error {
		rows, err := tx.Query(ctx, sql)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		var method, value string
		var n float64
		_, err = pgx.ForEachRow(rows, []any{&method, &value, &n}, func() error {
			if m := state.methods[PaymentMethod(method)]; m != nil {
				counts, label := target(m, value)
				if _, known := counts[label]; known {
					counts[label] += n
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	if err := count("top-ups", topUpsLastHourSQL, func(m *methodState, status string) (map[string]float64, string) {
		return m.started, status
	}); err != nil {
		return nil, err
	}
	if err := count("pending", pendingSQL, func(m *methodState, age string) (map[string]float64, string) {
		return m.pending, age
	}); err != nil {
		return nil, err
	}
	if err := count("failed", failedSQL, func(m *methodState, code string) (map[string]float64, string) {
		return m.failed, gateway.FailureReason(code)
	}); err != nil {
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
		for reason, n := range m.failed {
			stateFailed.WithLabelValues(string(method), reason).Set(n)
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
