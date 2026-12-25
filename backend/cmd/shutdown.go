package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// shutdownDrainTime is how long requests and jobs may take to finish. Interrupted jobs then
// get 2 more seconds. Docker kills the container 10 seconds after asking it to stop.
const shutdownDrainTime = 6 * time.Second

// shutdown waits for HTTP requests, running jobs and the hold cleanup at the same time. The
// context of the background work must have ended already.
func shutdown(server *http.Server, jobs interface{ Shutdown(context.Context) error }, cleanupDone <-chan struct{}, drainTime time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), drainTime)
	defer cancel()

	jobsErr := make(chan error, 1)
	go func() { jobsErr <- jobs.Shutdown(ctx) }()

	var errs []error
	if err := server.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("HTTP requests: %w", err))
	}
	select {
	case <-cleanupDone:
	case <-ctx.Done():
		errs = append(errs, errors.New("hold cleanup is still running"))
	}
	if err := <-jobsErr; err != nil {
		errs = append(errs, fmt.Errorf("worker: %w", err))
	}
	return errors.Join(errs...)
}
