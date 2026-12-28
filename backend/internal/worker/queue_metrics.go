package worker

import (
	"context"
	"fmt"
	"strings"

	"github.com/hash-walker/giki-wallet/internal/monitoring"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
)

// The job queue as recorded in the database. This shows whether jobs are really done,
// which GetStatus cannot: its heartbeat comes from another goroutine.
var (
	queueDue = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_jobs_due",
		Help: "Jobs whose start time has passed and that no worker has picked up.",
	}, []string{"job_type"})
	queueOldestDue = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_jobs_oldest_due_seconds",
		Help: "How long the oldest due job has been waiting, or 0.",
	}, []string{"job_type"})
	queueRetrying = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_jobs_retrying",
		Help: "Jobs that failed at least once and will be tried again.",
	}, []string{"job_type"})
	queueProcessing = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_jobs_processing",
		Help: "Jobs marked as being processed, by time since their last update.",
	}, []string{"job_type", "age"})
	queueFinished = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "giki_jobs_finished_last_15m",
		Help: "Jobs that completed, or failed for good, in the last 15 minutes.",
	}, []string{"job_type", "result"})
	queueRefreshed = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "giki_jobs_state_refresh_timestamp_seconds",
		Help: "Last time the job metrics were read from the database.",
	})
)

// QueueCollectors returns the job queue and scheduled task metrics for registration.
func QueueCollectors() []prometheus.Collector {
	return []prometheus.Collector{queueDue, queueOldestDue, queueRetrying, queueProcessing, queueFinished, taskOverdue, queueRefreshed}
}

// RunQueueMetrics refreshes the metrics every minute until ctx ends.
func RunQueueMetrics(ctx context.Context, databaseURL string) {
	monitoring.RunStateReader(ctx, databaseURL, "job", refreshQueueState)
}

const (
	otherEmailJob = "SEND_OTHER"
	otherJob      = "OTHER"
)

var queueJobTypes = []string{
	"SEND_STUDENT_VERIFY_EMAIL", "SEND_EMPLOYEE_WAIT_EMAIL", "SEND_EMPLOYEE_APPROVED_EMAIL",
	"SEND_EMPLOYEE_REJECTED_EMAIL", "SEND_TICKET_CONFIRMATION", "SEND_TICKET_CANCELLED",
	"SEND_ACCOUNT_CREATED_EMAIL", "SEND_PASSWORD_RESET_EMAIL", "RECONCILE_PAYMENT",
	otherEmailJob, otherJob,
}

type queueState struct {
	due, oldestDue, retrying                    float64
	processing, stuckUnderDay, stuckOverDay     float64
	completedLast15Minutes, failedLast15Minutes float64
}

// A job that a restart cut off stays PROCESSING until it is requeued after staleJobAfter. One
// that is still there after 15 minutes means that this does not work. Payloads and errors are never read here: they
// hold names, links and payment references.
const queueStateSQL = `
SELECT job_type,
       count(*) FILTER (WHERE status = 'PENDING' AND run_at <= NOW())::float8,
       COALESCE(EXTRACT(EPOCH FROM NOW() - min(run_at) FILTER (WHERE status = 'PENDING' AND run_at <= NOW())), 0)::float8,
       count(*) FILTER (WHERE status = 'PENDING' AND retry_count > 0)::float8,
       count(*) FILTER (WHERE status = 'PROCESSING' AND updated_at > NOW() - INTERVAL '15 minutes')::float8,
       count(*) FILTER (WHERE status = 'PROCESSING' AND updated_at <= NOW() - INTERVAL '15 minutes'
                          AND updated_at > NOW() - INTERVAL '24 hours')::float8,
       count(*) FILTER (WHERE status = 'PROCESSING' AND updated_at <= NOW() - INTERVAL '24 hours')::float8,
       count(*) FILTER (WHERE status = 'COMPLETED' AND updated_at > NOW() - INTERVAL '15 minutes')::float8,
       count(*) FILTER (WHERE status = 'FAILED' AND updated_at > NOW() - INTERVAL '15 minutes')::float8
FROM giki_wallet.jobs
GROUP BY job_type`

func readQueueState(ctx context.Context, tx pgx.Tx) (map[string]*queueState, error) {
	states := make(map[string]*queueState, len(queueJobTypes))
	for _, jobType := range queueJobTypes {
		states[jobType] = &queueState{}
	}
	rows, err := tx.Query(ctx, queueStateSQL)
	if err != nil {
		return nil, err
	}
	var jobType string
	var row queueState
	_, err = pgx.ForEachRow(rows, []any{&jobType, &row.due, &row.oldestDue, &row.retrying,
		&row.processing, &row.stuckUnderDay, &row.stuckOverDay,
		&row.completedLast15Minutes, &row.failedLast15Minutes}, func() error {
		state, known := states[jobType]
		if !known {
			// Labels stay a fixed set, whatever the table holds.
			state = states[otherJob]
			if strings.HasPrefix(jobType, "SEND_") {
				state = states[otherEmailJob]
			}
		}
		state.add(row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return states, nil
}

func (s *queueState) add(row queueState) {
	s.due += row.due
	s.oldestDue = max(s.oldestDue, row.oldestDue)
	s.retrying += row.retrying
	s.processing += row.processing
	s.stuckUnderDay += row.stuckUnderDay
	s.stuckOverDay += row.stuckOverDay
	s.completedLast15Minutes += row.completedLast15Minutes
	s.failedLast15Minutes += row.failedLast15Minutes
}

func refreshQueueState(ctx context.Context, tx pgx.Tx) error {
	states, err := readQueueState(ctx, tx)
	if err != nil {
		return err
	}
	for jobType, s := range states {
		queueDue.WithLabelValues(jobType).Set(s.due)
		queueOldestDue.WithLabelValues(jobType).Set(s.oldestDue)
		queueRetrying.WithLabelValues(jobType).Set(s.retrying)
		queueProcessing.WithLabelValues(jobType, "under_15m").Set(s.processing)
		queueProcessing.WithLabelValues(jobType, "15m_to_24h").Set(s.stuckUnderDay)
		queueProcessing.WithLabelValues(jobType, "over_24h").Set(s.stuckOverDay)
		queueFinished.WithLabelValues(jobType, "completed").Set(s.completedLast15Minutes)
		queueFinished.WithLabelValues(jobType, "failed").Set(s.failedLast15Minutes)
	}
	if err := refreshOverdueTasks(ctx, tx); err != nil {
		return fmt.Errorf("overdue tasks: %w", err)
	}
	queueRefreshed.SetToCurrentTime()
	return nil
}
