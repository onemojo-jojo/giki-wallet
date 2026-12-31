package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeJobs struct{ err error }

func (f fakeJobs) Shutdown(context.Context) error { return f.err }

func TestShutdownWaitsForARunningRequest(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	status := make(chan int, 1)
	go func() {
		resp, err := http.Get(server.URL)
		if err != nil {
			status <- 0
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	<-started

	cleanupDone := make(chan struct{})
	close(cleanupDone)
	require.NoError(t, shutdown(server.Config, fakeJobs{}, cleanupDone, 5*time.Second))
	require.Equal(t, http.StatusNoContent, <-status)
}

func TestShutdownReportsWhatIsStillRunning(t *testing.T) {
	err := shutdown(&http.Server{}, fakeJobs{context.DeadlineExceeded}, make(chan struct{}), 50*time.Millisecond)
	require.ErrorContains(t, err, "hold cleanup")
	require.ErrorContains(t, err, "worker")
}
