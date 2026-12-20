package inference

import (
	"net/http"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

func (service *Service) ServeMessage(
	response http.ResponseWriter,
	request *http.Request,
	principal apikey.Principal,
) {
	response.Header().Set("Cache-Control", "no-store")
	if service == nil || service.catalog == nil || service.broker == nil || service.quota == nil || service.now == nil {
		writeClaudeInferenceError(response, request, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
		return
	}
	acceptedAt := service.now()
	parsed, raw, estimatedWork, err := readClaudeRequest(request)
	if err != nil {
		status, code, message := service.requestFailure(request, err, "The Messages request is invalid or unsupported.")
		writeClaudeInferenceError(response, request, status, code, message)
		return
	}
	defer clear(raw)
	var responder claudeResponder
	if parsed.searchOnly() {
		if service.claudeSearch == nil {
			writeClaudeInferenceError(response, request, http.StatusBadRequest, "web_search_unavailable", "Web search requires a configured search provider.")
			return
		}
		responder.search = func(query string) searchResult { return service.claudeSearch.run(request.Context(), query) }
		parallel := false
		parsed.translated.ParallelToolCalls = &parallel
	}
	publicName := parsed.Model
	parsed.Model = server.AnthropicLogicalModel(request.Context(), publicName)
	parsed.translated.Model = parsed.Model
	service.proxyInference(
		response, request, principal, parsed.Model, estimatedWork, estimatedClaudeTokens(parsed, len(raw)), acceptedAt,
		metering.ProtocolClaude, metering.EndpointMessages, parsed.Stream, parsed.translated.usesTools(), &parsed.translated, sessionAffinity(request, principal.APIKeyID, parsed.translated),
		func(t catalog.DispatchTarget) ([]byte, error) {
			return rewriteThinkingChat(parsed.translated, t, "")
		},
		func(response http.ResponseWriter, upstream upstreamhttp.StreamingResponse, _ string, now func() time.Time, track *InflightRecord) (responseObservation, error) {
			return responder.forwardClaudeResponse(response, upstream, parsed.Stream, publicName, now, track)
		},
		writeClaudeInferenceError,
	)
}

func writeClaudeInferenceError(
	response http.ResponseWriter,
	_ *http.Request,
	status int,
	code string,
	message string,
) {
	errorType := "api_error"
	if status == 400 || status == 413 || status == 422 {
		errorType = "invalid_request_error"
	}
	switch code {
	case "validation_failed":
		errorType = "invalid_request_error"
	case "logical_model_not_found":
		errorType = "not_found_error"
	case "queue_full", "upstream_overloaded", "concurrency_limit_exceeded", "request_rate_limit_exceeded",
		"token_rate_limit_exceeded", "daily_token_limit_exceeded", "monthly_token_limit_exceeded",
		"usage_limit_exceeded":
		errorType = "rate_limit_error"
	case "model_unavailable":
		errorType = "overloaded_error"
	}
	body := map[string]any{
		"type": "error", "error": map[string]string{"type": errorType, "message": message, "code": code},
	}
	if requestID := response.Header().Get("X-Request-ID"); requestID != "" {
		response.Header().Set("request-id", requestID)
		body["request_id"] = requestID
	}
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = jsonEncode(response, body)
}
