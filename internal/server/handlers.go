package server

import (
	"context"
	"encoding/json"
	"net/http"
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

// NewOpenAIHandler exposes explicit stage-zero placeholders at the planned
// OpenAI-compatible endpoints.
func NewOpenAIHandler() http.Handler {
	mux := http.NewServeMux()
	notImplemented := func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusNotImplemented, map[string]any{
			"error": map[string]string{
				"message": "OpenAI-compatible inference is not implemented in stage 0",
				"type":    "not_implemented",
				"code":    "not_implemented",
			},
		})
	}
	mux.HandleFunc("GET /v1/models", notImplemented)
	mux.HandleFunc("POST /v1/chat/completions", notImplemented)
	return mux
}

// NewAnthropicHandler exposes an explicit stage-zero placeholder at the
// planned Claude Messages endpoint.
func NewAnthropicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", func(response http.ResponseWriter, _ *http.Request) {
		writeJSON(response, http.StatusNotImplemented, map[string]any{
			"type": "error",
			"error": map[string]string{
				"type":    "not_implemented_error",
				"message": "Claude-compatible inference is not implemented in stage 0",
			},
		})
	})
	return mux
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}
