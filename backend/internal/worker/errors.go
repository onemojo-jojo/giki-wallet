package worker

import "errors"

var (
	// ErrJobOwnershipLost is returned when a worker no longer holds the PROCESSING lease.
	ErrJobOwnershipLost = errors.New("job lease ownership lost")
	// ErrShutdownDrainTimeout means in-flight handlers did not finish before the deadline.
	ErrShutdownDrainTimeout = errors.New("worker shutdown drain timeout")
)

// ShutdownPhase identifies stages of JobWorker.Shutdown for tests and diagnostics.
type ShutdownPhase string

const (
	ShutdownPhaseJobLoopsWait  ShutdownPhase = "job_loops_wait"
	ShutdownPhaseInflightWait    ShutdownPhase = "inflight_wait"
	ShutdownPhaseStatusLoopWait  ShutdownPhase = "status_loop_wait"
	ShutdownPhaseComplete        ShutdownPhase = "complete"
)