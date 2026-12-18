package admin

import (
	"errors"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"net/http"
)

func (h *handler) schedulerSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if _, err := h.authorizeOwnerRead(r); err != nil {
			h.writeAPIKeyAuthError(w, err)
			return
		}
		s, err := h.catalog.GetSchedulerSettings(r.Context())
		if err != nil {
			writeError(w, 500, "internal_error", "读取调度设置失败")
			return
		}
		writeJSON(w, 200, s)
		return
	}
	user, err := h.authorizeOwnerMutation(r)
	if err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	ctx, err := catalogAuditContext(r, user)
	if err != nil {
		h.writeLogicalModelError(w, err)
		return
	}
	var input catalog.SchedulerSettings
	if !h.decodeJSON(w, r, &input) {
		return
	}
	s, err := h.catalog.SaveSchedulerSettings(ctx, input)
	if err != nil {
		if errors.Is(err, catalog.ErrInvalidInput) || errors.Is(err, catalog.ErrRevisionConflict) {
			h.writeLogicalModelError(w, err)
		} else {
			writeError(w, 500, "internal_error", "保存调度设置失败")
		}
		return
	}
	h.runtimePressure.ApplyQueueLimits(s.Revision, s.MaxQueued, s.MaxQueueWork, *s.Policy)
	writeJSON(w, 200, s)
}
