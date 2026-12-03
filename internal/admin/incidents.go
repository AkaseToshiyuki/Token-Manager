package admin

import (
	"context"
	"errors"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/alerts"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
)

func (handler *handler) registerIncidentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/incidents", handler.listIncidents)
	mux.HandleFunc("POST /api/admin/v1/incidents/{id}/acknowledge", handler.acknowledgeIncident)
	mux.HandleFunc("GET /api/admin/v1/notification-settings/health", handler.thresholds)
	mux.HandleFunc("PUT /api/admin/v1/notification-settings/health", handler.thresholds)
	mux.HandleFunc("GET /api/admin/v1/notification-settings/smtp", handler.getSMTPSettings)
	mux.HandleFunc("PUT /api/admin/v1/notification-settings/smtp", handler.updateSMTPSettings)
	mux.HandleFunc("POST /api/admin/v1/notification-settings/smtp/test", handler.testSMTPSettings)
	mux.HandleFunc("GET /api/admin/v1/notification-deliveries", handler.listNotificationDeliveries)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/incidents", "GET", http.MethodGet)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/incidents/{id}/acknowledge", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/notification-settings/smtp", "GET, PUT", http.MethodGet, http.MethodPut)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/notification-settings/smtp/test", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/notification-deliveries", "GET", http.MethodGet)
}

func (handler *handler) listIncidents(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	incidents, err := handler.alerts.ListIncidents(request.Context())
	if err != nil {
		handler.writeIncidentError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": incidents})
}

func (handler *handler) acknowledgeIncident(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeIncidentError(response, alerts.ErrInvalidInput)
		return
	}
	var body struct {
		Revision int64 `json:"revision"`
	}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	incident, err := handler.alerts.Acknowledge(alertAuditContext(request, user), request.PathValue("id"), body.Revision)
	if err != nil {
		handler.writeIncidentError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, incident)
}

func alertAuditContext(request *http.Request, user auth.User) context.Context {
	meta := requestMeta(request)
	return alerts.WithAuditMetadata(request.Context(), alerts.AuditMetadata{
		ActorAdminID: user.ID, RequestID: meta.RequestID, RemoteAddr: meta.RemoteAddr,
	})
}

func (handler *handler) writeIncidentError(response http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, alerts.ErrPasswordDestinationChanged):
		writeError(response, http.StatusBadRequest, "validation_failed", "SMTP 主机、端口、TLS 模式或用户名已改变，请重新输入密码，或同时清除用户名和已保存密码。")
	case errors.Is(err, alerts.ErrInvalidInput):
		writeError(response, http.StatusBadRequest, "validation_failed", "告警请求参数无效")
	case errors.Is(err, alerts.ErrNotFound):
		writeError(response, http.StatusNotFound, "incident_not_found", "告警事件不存在")
	case errors.Is(err, alerts.ErrRevisionConflict):
		writeError(response, http.StatusConflict, "revision_conflict", "告警事件已被其他管理员或健康监测更新")
	case errors.Is(err, alerts.ErrNoChanges):
		writeError(response, http.StatusConflict, "no_changes", "告警事件当前状态不能确认")
	case errors.Is(err, alerts.ErrForbidden):
		writeError(response, http.StatusForbidden, "owner_required", "该操作需要 Owner 权限")
	default:
		writeError(response, http.StatusInternalServerError, "internal_error", "告警管理服务处理请求失败")
	}
}

func (h *handler) thresholds(w http.ResponseWriter, r *http.Request) {
	var result alerts.ThresholdRule
	var err error
	if r.Method == http.MethodGet {
		if _, e := h.authorizeOwnerRead(r); e != nil {
			h.writeAPIKeyAuthError(w, e)
			return
		}
		result, err = h.alerts.ThresholdRule(r.Context())
	} else {
		user, e := h.authorizeOwnerMutation(r)
		if e != nil {
			h.writeAPIKeyAuthError(w, e)
			return
		}
		if !h.decodeJSON(w, r, &result) {
			return
		}
		result, err = h.alerts.SaveThresholdRule(alertAuditContext(r, user), result)
	}
	if err != nil {
		h.writeIncidentError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
