package audit

import (
	"context"
	"log/slog"

	"github.com/hash-walker/giki-wallet/internal/logging"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/prometheus/client_golang/prometheus"
)

var (
	// Counted even when the event cannot be saved, so a broken table does not hide an attack.
	securityEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "giki_security_events_total",
		Help: "Security events, such as sign-ins and admin changes.",
	}, []string{"action", "status"})
	writeFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "giki_security_event_write_failures_total",
		Help: "Security events that were not saved. canceled means that the caller hung up first.",
	}, []string{"reason"})
	knownActions = map[string]bool{}
)

func init() {
	for _, action := range []string{
		ActionLoginAttempt, ActionLoginSuccess, ActionLoginFailure, ActionLoginCaptcha, ActionBookingCaptcha,
		ActionCaptchaFailure, ActionLogout, ActionRegister, ActionPasswordChange, ActionAdminCreateUser,
		ActionAdminDeleteUser, ActionAdminUpdateUser, ActionAdminRejectEmployee, ActionAdminCreateTrip,
		ActionAdminUpdateTrip, ActionAdminDeleteTrip, ActionAdminCancelTrip, ActionAdminUpdateQuotaOverride,
		ActionAdminUpdateSetting,
	} {
		knownActions[action] = true
		securityEvents.WithLabelValues(action, StatusSuccess)
		securityEvents.WithLabelValues(action, StatusFailure)
	}
	writeFailures.WithLabelValues("error")
	writeFailures.WithLabelValues("canceled")
}

// Collectors returns the security metrics.
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{securityEvents, writeFailures}
}

func record(ctx context.Context, event Event, err error) {
	action, status := event.Action, event.Status
	if !knownActions[action] {
		action = "OTHER"
	}
	if status != StatusSuccess {
		status = StatusFailure
	}
	securityEvents.WithLabelValues(action, status).Inc()
	if err == nil {
		return
	}
	reason := "error"
	if ctx.Err() == context.Canceled {
		reason = "canceled"
	}
	writeFailures.WithLabelValues(reason).Inc()
	slog.LogAttrs(ctx, slog.LevelError, "security event not saved", logging.Source(middleware.GetRequestID(ctx)),
		slog.String("action", action), slog.String("reason", reason), slog.Any("error", err))
}
