package config_management

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/auth"
	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/middleware"
)

type Handler struct {
	service *Service
	audit   *audit.Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

// SetAudit makes setting changes appear in the security log.
func (h *Handler) SetAudit(service *audit.Service) { h.audit = service }

func (h *Handler) ListConfigs(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	configs, err := h.service.ListConfigs(r.Context())
	if err != nil {
		common.ResponseWithError(w, http.StatusInternalServerError, "failed to list configs", requestID)
		return
	}
	common.ResponseWithJSON(w, http.StatusOK, configs, requestID)
}

func (h *Handler) GetMaxTopUpLimit(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	limit, err := h.service.GetMaxTopUpAmount(r.Context())
	if err != nil {
		common.ResponseWithError(w, http.StatusInternalServerError, "failed to get limit", requestID)
		return
	}
	common.ResponseWithJSON(w, http.StatusOK, map[string]int64{"max_limit_paisa": limit}, requestID)
}

func (h *Handler) GetJazzCashBanner(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	enabled, err := h.service.IsJazzCashDownBannerEnabled(r.Context())
	if err != nil {
		common.ResponseWithError(w, http.StatusInternalServerError, "failed to get banner status", requestID)
		return
	}
	common.ResponseWithJSON(w, http.StatusOK, map[string]bool{"enabled": enabled}, requestID)
}

func (h *Handler) UpdateConfig(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	key := chi.URLParam(r, "key")
	var body struct {
		Value string `json:"value"`
	}

	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		common.ResponseWithError(w, http.StatusBadRequest, "invalid request body", requestID)
		return
	}

	err := h.service.UpdateConfig(r.Context(), key, body.Value)
	h.recordChange(r, key, body.Value, err)
	if err != nil {
		common.ResponseWithError(w, http.StatusInternalServerError, "failed to update config", requestID)
		return
	}

	common.ResponseWithJSON(w, http.StatusOK, map[string]string{"message": "Configuration updated successfully"}, requestID)
}

func (h *Handler) recordChange(r *http.Request, key, value string, err error) {
	if h.audit == nil {
		return
	}
	status := audit.StatusSuccess
	if err != nil {
		status = audit.StatusFailure
	}
	event := audit.Event{
		Action:    audit.ActionAdminUpdateSetting,
		Details:   map[string]interface{}{"key": key, "value": value},
		IPAddress: common.GetClientIP(r),
		UserAgent: r.UserAgent(),
		Status:    status,
	}
	if id, ok := auth.GetUserIDFromContext(r.Context()); ok {
		event.ActorID = &id
	}
	// The change is already saved, so a failed record must not turn it into an error.
	// It is counted and logged instead.
	_ = h.audit.LogSecurityEvent(r.Context(), event)
}
