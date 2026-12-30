package middleware

import (
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"net/http"
	"runtime/debug"

	std_errors "errors"

	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/logging"
	"github.com/hash-walker/giki-wallet/internal/monitoring"
)

func ErrorHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				monitoring.PanicsRecovered.Inc()
				requestID := GetRequestID(r.Context())

				log.Printf("PANIC RECOVERED: requestID=%s, path=%s, method=%s, error=%v\n%s",
					requestID, r.URL.Path, r.Method, err, string(debug.Stack()))

				appErr := errors.ErrInternal
				common.ResponseWithError(w, appErr.StatusCode, appErr.Message, requestID)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func HandleError(w http.ResponseWriter, err error, requestID string) {
	if err == nil {
		return
	}

	LogAppError(err, requestID)

	var appErr *errors.AppError
	if std_errors.As(err, &appErr) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(appErr.StatusCode)

		response := common.APIResponse{
			Success: false,
			Error: map[string]interface{}{
				"code":    appErr.Code,
				"message": appErr.Message,
				"details": appErr.Details,
			},
			Meta: common.ResponseMeta{
				RequestID: requestID,
			},
		}

		_ = json.NewEncoder(w).Encode(response)
		return
	}

	appErr = errors.ErrInternal
	response := common.APIResponse{
		Success: false,
		Error: map[string]string{
			"code":    appErr.Code,
			"message": appErr.Message,
		},
		Meta: common.ResponseMeta{
			RequestID: requestID,
		},
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(appErr.StatusCode)
	_ = json.NewEncoder(w).Encode(response)
}

func LogAppError(err error, requestID string) {
	if err == nil {
		return
	}

	var appErr *errors.AppError
	if std_errors.As(err, &appErr) {

		// Refusing a request, such as for a full trip, is not a fault. Background tasks
		// only report faults.
		level := slog.LevelError
		if appErr.StatusCode < http.StatusInternalServerError && logging.ValidRequestID(requestID) {
			level = slog.LevelInfo
		}
		attrs := []slog.Attr{logging.Source(requestID), slog.String("code", appErr.Code)}
		if appErr.Err != nil {
			attrs = append(attrs, slog.Any("error", appErr.Err))
		}
		slog.LogAttrs(context.Background(), level, appErr.Message, attrs...)
		return
	}

	slog.LogAttrs(context.Background(), slog.LevelError, "unknown error", logging.Source(requestID), slog.Any("error", err))
}
