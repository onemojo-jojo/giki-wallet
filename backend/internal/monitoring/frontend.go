package monitoring

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"

	"github.com/didip/tollbooth/v7"
	"github.com/prometheus/client_golang/prometheus"
)

// frontendKinds is every event that frontend/src/lib/report.ts and
// frontend/public/boot-check.js send. A browser sends each kind at most once per page load.
var frontendKinds = []string{
	"started",             // the app's code ran
	"load_failed",         // the app's code did not load or could not start
	"crash",               // a page was replaced by the crash page
	"script_error",        // an uncaught error in the app's code
	"unhandled_rejection", // the same, in asynchronous code
}

var frontendEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "giki_frontend_events_total",
	Help: "Events reported by browsers. version says whether the page comes from the same commit as the backend.",
}, []string{"kind", "version"})

// Every series starts at zero, so the first event counts as an increase.
func init() {
	for _, kind := range frontendKinds {
		for _, version := range []string{"same", "different", "unknown"} {
			frontendEvents.WithLabelValues(kind, version)
		}
	}
}

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// FrontendStatus counts events from browsers. It is public and anybody can send false
// events, so it accepts only fixed values, stores and logs nothing, and has one limit for
// all senders together: students share an address, and an attacker can invent one.
func FrontendStatus() http.HandlerFunc {
	limit := tollbooth.NewLimiter(50, nil).SetBurst(500)
	return func(w http.ResponseWriter, r *http.Request) {
		if limit.LimitReached("frontend") {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var event struct {
			Kind     string `json:"kind"`
			Revision string `json:"revision"`
		}
		body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 200))
		body.DisallowUnknownFields()
		if err := body.Decode(&event); err != nil || !slices.Contains(frontendKinds, event.Kind) ||
			(event.Revision != "" && !commitSHA.MatchString(event.Revision)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, err := body.Token(); !errors.Is(err, io.EOF) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		version := "different"
		switch {
		case event.Revision == "" || !commitSHA.MatchString(Revision):
			version = "unknown"
		case event.Revision == Revision:
			version = "same"
		}
		frontendEvents.WithLabelValues(event.Kind, version).Inc()
		w.WriteHeader(http.StatusNoContent)
	}
}
