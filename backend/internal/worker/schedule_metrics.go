package worker

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
)

var taskOverdue = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Name: "giki_scheduled_task_overdue_seconds",
	Help: "How long the oldest item that a scheduled task should have handled has been waiting, or 0.",
}, []string{"task"})

// A scheduled task that stops or keeps failing leaves its work behind, so its rows show
// that whatever the reason. Nothing shows while there is nothing to do. These conditions
// repeat those of the tasks: AutoOpenTrips, AutoCloseTrips and the Prune queries here, and
// GetStalePendingTransactions in the payment package. Change them together.
//
// Trips that close because they are full are left out: the row does not say since when.
var overdueTaskSQL = map[string]string{
	"open_trips": `
SELECT NOW() - min(departure_time - booking_open_offset_minutes * INTERVAL '1 minute')
FROM giki_transport.trip
WHERE status = 'SCHEDULED'
  AND departure_time - booking_open_offset_minutes * INTERVAL '1 minute' <= NOW()`,

	"close_trips": `
SELECT NOW() - min(departure_time - booking_close_offset_minutes * INTERVAL '1 minute')
FROM giki_transport.trip
WHERE status = 'OPEN'
  AND departure_time - booking_close_offset_minutes * INTERVAL '1 minute' <= NOW()`,

	// 150 seconds is pollingLeaseSeconds in the payment package.
	"payment_sweep": `
SELECT NOW() - min(due.since)
FROM (SELECT GREATEST(gt.created_at + INTERVAL '3 minutes',
                      CASE WHEN gt.is_polling THEN gt.updated_at + INTERVAL '150 seconds' END,
                      jobs.last_update,
                      CASE WHEN gt.created_at < NOW() - INTERVAL '24 hours'
                           THEN jobs.last_created + INTERVAL '6 hours' END) AS since
      FROM giki_wallet.gateway_transactions gt
      LEFT JOIN (SELECT payload->>'txn_ref_no' AS ref, max(updated_at) AS last_update,
                        max(created_at) AS last_created, bool_or(status IN ('PENDING', 'PROCESSING')) AS active
                 FROM giki_wallet.jobs
                 WHERE job_type = 'RECONCILE_PAYMENT'
                 GROUP BY 1) jobs ON jobs.ref = gt.txn_ref_no
      WHERE gt.status IN ('PENDING', 'UNKNOWN')
        AND jobs.active IS NOT TRUE) due
WHERE due.since <= NOW()`,

	"prune_jobs": `
SELECT NOW() - min(updated_at) - INTERVAL '7 days'
FROM giki_wallet.jobs
WHERE status IN ('COMPLETED', 'FAILED') AND updated_at < NOW() - INTERVAL '7 days'`,

	"prune_access_tokens": `
SELECT NOW() - min(expires_at) - INTERVAL '24 hours'
FROM giki_wallet.access_tokens
WHERE expires_at < NOW() - INTERVAL '24 hours'`,

	"prune_refresh_tokens": `
SELECT NOW() - min(expires_at) - INTERVAL '24 hours'
FROM giki_wallet.refresh_tokens
WHERE expires_at < NOW() - INTERVAL '24 hours'`,
}

func readOverdueTasks(ctx context.Context, tx pgx.Tx) (map[string]float64, error) {
	overdue := make(map[string]float64, len(overdueTaskSQL))
	for task, sql := range overdueTaskSQL {
		var seconds float64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(EXTRACT(EPOCH FROM (`+sql+`)), 0)::float8`).Scan(&seconds); err != nil {
			return nil, err
		}
		overdue[task] = seconds
	}
	return overdue, nil
}

func refreshOverdueTasks(ctx context.Context, tx pgx.Tx) error {
	overdue, err := readOverdueTasks(ctx, tx)
	if err != nil {
		return err
	}
	for task, seconds := range overdue {
		taskOverdue.WithLabelValues(task).Set(seconds)
	}
	return nil
}
