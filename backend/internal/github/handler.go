package github

import (
	"net/http"

	"github.com/hash-walker/giki-wallet/internal/common"
	"github.com/hash-walker/giki-wallet/internal/middleware"
)

type Handler struct {
	contributors *ContributorCache
}

func NewHandler(contributors *ContributorCache) *Handler {
	return &Handler{contributors: contributors}
}

// GetContributors is public, like the About page.
func (h *Handler) GetContributors(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())

	contributors, err := h.contributors.Get(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			return // The visitor left; there is no one to answer.
		}
		middleware.HandleError(w, err, requestID)
		return
	}

	common.ResponseWithJSON(w, http.StatusOK, contributors, requestID)
}
