package worker

import "time"

// Lease timing is enforced in SQL (internal/worker/sql/queries.sql) using the
// intervals below. Change both Go and SQL together if these values move.
const (
	jobLeaseDuration              = 2 * time.Minute
	jobLeaseRenewInterval         = 30 * time.Second
	legacyProcessingStaleDuration = 10 * time.Minute
)
