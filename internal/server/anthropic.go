package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

const supportedAnthropicVersion = "2023-06-01"

type AnthropicMessageHandler interface {
	ServeMessage(http.ResponseWriter, *http.Request, apikey.Principal)
}

type anthropicPrincipalKey struct{}

// NewAnthropicHandler exposes the Claude-compatible inference security
// domain. Authentication, scope, and version validation always precede the
// first request-body read.
func NewAnthropicHandler(
	authenticator InferenceAuthenticator,
	messageHandlers ...AnthropicMessageHandler,
) http.Handler {
	var messages AnthropicMessageHandler
	if len(messageHandlers) > 0 {
		messages = messageHandlers[0]
	}
	mux := http.NewServeMux()
	mux.Handle("POST /v1/messages", requireAnthropicPrincipal(authenticator, http.HandlerFunc(
		func(response http.ResponseWriter, request *http.Request) {
			principal, ok := request.Context().Value(anthropicPrincipalKey{}).(apikey.Principal)
			if !ok {
				writeAnthropicError(response, request, http.StatusInternalServerError, "api_error", "TokenManager could not complete the request.")
				return
			}
			if messages == nil {
				writeAnthropicError(response, request, http.StatusNotImplemented, "not_implemented_error", "Claude-compatible Messages is not implemented yet.")
				return
			}
			messages.ServeMessage(response, request, principal)
		},
	)))
	return mux
}

func requireAnthropicPrincipal(authenticator InferenceAuthenticator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.URL.RawQuery != "" || len(request.Header.Values("Authorization")) != 0 ||
			len(request.Header.Values("anthropic-beta")) != 0 {
			writeAnthropicError(response, request, http.StatusBadRequest, "invalid_request_error", "The request headers are invalid or unsupported.")
			return
		}
		versions := request.Header.Values("anthropic-version")
		if len(versions) != 1 || versions[0] != supportedAnthropicVersion {
			writeAnthropicError(response, request, http.StatusBadRequest, "invalid_request_error", "The anthropic-version header is missing or unsupported.")
			return
		}
		values := request.Header.Values("x-api-key")
		if len(values) != 1 || values[0] == "" || authenticator == nil {
			writeAnthropicError(response, request, http.StatusUnauthorized, "authentication_error", "Invalid API key.")
			return
		}
		raw := []byte(values[0])
		principal, err := authenticator.Authenticate(request.Context(), raw)
		clear(raw)
		if err != nil {
			if errors.Is(err, apikey.ErrInvalidAPIKey) {
				writeAnthropicError(response, request, http.StatusUnauthorized, "authentication_error", "Invalid API key.")
				return
			}
			writeAnthropicError(response, request, http.StatusInternalServerError, "api_error", "TokenManager could not complete the request.")
			return
		}
		if !principalHasScope(principal, apikey.ScopeClaude) {
			writeAnthropicError(response, request, http.StatusForbidden, "permission_error", "API key is not authorized for the Claude API.")
			return
		}
		ctx := context.WithValue(request.Context(), anthropicPrincipalKey{}, principal)
		next.ServeHTTP(response, request.WithContext(ctx))
	})
}

func writeAnthropicError(response http.ResponseWriter, request *http.Request, status int, errorType, message string) {
	body := map[string]any{
		"type":  "error",
		"error": map[string]string{"type": errorType, "message": message},
	}
	if requestID := RequestID(request.Context()); requestID != "" {
		response.Header().Set("request-id", requestID)
		body["request_id"] = requestID
	}
	writeJSON(response, status, body)
}
