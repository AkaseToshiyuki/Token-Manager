package admin

import "net/http"

func (handler *handler) getOverview(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if request.URL.RawQuery != "" {
		writeError(response, http.StatusBadRequest, "validation_failed", "总览接口不接受查询参数")
		return
	}
	result, err := handler.metering.QueryOverview(request.Context())
	if err != nil {
		writeError(response, http.StatusInternalServerError, "internal_error", "无法读取运行总览")
		return
	}
	writeJSON(response, http.StatusOK, result)
}
