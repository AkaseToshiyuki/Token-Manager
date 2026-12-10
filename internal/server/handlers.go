package server

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/version"
)

// ReadinessCheck returns nil only when the process can accept useful work.
type ReadinessCheck func(context.Context) error

// NewAdminHandler returns the management handler with liveness/readiness
// probes, management API, and the embedded SPA. The variadic API preserves a
// small constructor for probe-only tests while production passes one handler.
func NewAdminHandler(readiness ReadinessCheck, frontend http.Handler, managementAPI ...http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, map[string]string{"status": "ok"})
	})
	// server-info 与 healthz/readyz 同为公开探针：无需管理会话，只暴露
	// 发布版本号，供前端角标与部署核对版本使用，不含任何敏感信息。
	mux.HandleFunc("GET /api/admin/v1/server-info", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusOK, map[string]string{"version": version.Version})
	})
	mux.HandleFunc("GET /readyz", func(response http.ResponseWriter, request *http.Request) {
		if readiness == nil || readiness(request.Context()) != nil {
			writeJSON(response, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
		writeJSON(response, http.StatusOK, map[string]string{"status": "ready"})
	})
	if len(managementAPI) > 0 && managementAPI[0] != nil {
		mux.Handle("/api/admin/v1/", managementAPI[0])
	}
	if frontend != nil {
		mux.Handle("/", frontend)
	}
	return mux
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}
