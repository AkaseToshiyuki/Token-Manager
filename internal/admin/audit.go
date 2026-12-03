package admin

import (
	"net/http"
	"strconv"
)

func (handler *handler) auditLogs(w http.ResponseWriter, r *http.Request) {
	if _, err := handler.authorizeOwnerRead(r); err != nil {
		handler.writeAPIKeyAuthError(w, err)
		return
	}
	var before int64
	var outcome string
	for key, values := range r.URL.Query() {
		if len(values) != 1 {
			writeError(w, 400, "validation_failed", "审计查询参数无效")
			return
		}
		switch key {
		case "before":
			val, err := strconv.ParseInt(values[0], 10, 64)
			if err != nil || val <= 0 {
				writeError(w, 400, "validation_failed", "分页位置无效")
				return
			}
			before = val
		case "outcome":
			outcome = values[0]
			if outcome != "success" && outcome != "failure" && outcome != "denied" {
				writeError(w, 400, "validation_failed", "审计结果无效")
				return
			}
		default:
			writeError(w, 400, "validation_failed", "审计查询参数无效")
			return
		}
	}
	page, err := handler.auth.ListAudit(r.Context(), before, outcome)
	if err != nil {
		writeError(w, 500, "internal_error", "读取审计日志失败")
		return
	}
	writeJSON(w, 200, page)
}
