package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
)

func (handler *handler) registerUsageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/overview", handler.getOverview)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/overview", http.MethodGet, http.MethodGet)
	mux.HandleFunc("GET /api/admin/v1/usage", handler.getUsage)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/usage", http.MethodGet, http.MethodGet)
}

func (handler *handler) getUsage(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	query, err := parseUsageQuery(request)
	if err != nil {
		writeError(response, http.StatusBadRequest, "validation_failed", "用量查询参数无效")
		return
	}
	report, err := handler.metering.QueryUsage(request.Context(), query)
	if err != nil {
		switch {
		case errors.Is(err, metering.ErrInvalidInput):
			writeError(response, http.StatusBadRequest, "validation_failed", "用量查询参数无效")
		case errors.Is(err, metering.ErrNotFound):
			writeError(response, http.StatusNotFound, "usage_filter_not_found", "筛选资源不存在")
		default:
			writeError(response, http.StatusInternalServerError, "internal_error", "无法读取用量统计")
		}
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, report)
}

func parseUsageQuery(request *http.Request) (metering.UsageQuery, error) {
	values := request.URL.Query()
	allowed := map[string]bool{
		"from": true, "to": true, "bucket": true,
		"api_key_id": true, "logical_model_id": true, "backend_id": true,
	}
	for name, entries := range values {
		if !allowed[name] || len(entries) != 1 {
			return metering.UsageQuery{}, metering.ErrInvalidInput
		}
	}
	for _, required := range []string{"from", "to", "bucket"} {
		if len(values[required]) != 1 || values[required][0] == "" {
			return metering.UsageQuery{}, metering.ErrInvalidInput
		}
	}
	from, err := strconv.ParseInt(values.Get("from"), 10, 64)
	if err != nil {
		return metering.UsageQuery{}, metering.ErrInvalidInput
	}
	to, err := strconv.ParseInt(values.Get("to"), 10, 64)
	if err != nil {
		return metering.UsageQuery{}, metering.ErrInvalidInput
	}
	return metering.UsageQuery{
		From: time.UnixMilli(from), To: time.UnixMilli(to), Bucket: metering.UsageBucket(values.Get("bucket")),
		APIKeyID: values.Get("api_key_id"), LogicalModelID: values.Get("logical_model_id"),
		BackendID: values.Get("backend_id"),
	}, nil
}
