package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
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
	models InferenceModelCatalog,
	messages AnthropicMessageHandler,
	aliases ...config.AnthropicModelAlias,
) http.Handler {
	mux := http.NewServeMux()
	registerMetrics(mux, authenticator, apikey.ScopeClaude, messages)
	byName, byID := map[string]string{}, map[string]string{}
	for _, a := range aliases {
		byName[a.Model], byID[a.ID] = a.ID, a.Model
	}
	discovery := requireAnthropicAccess(authenticator, anthropicModelHandler(models, byName), true)
	mux.Handle("GET /v1/models", discovery)
	mux.Handle("GET /v1/models/{name...}", discovery)
	mux.Handle("GET /v1/queue", requireAnthropicPrincipal(authenticator, queueHandler(messages, "claude", anthropicPrincipalKey{})))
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
			if len(byID) > 0 {
				request = request.WithContext(context.WithValue(request.Context(), anthropicAliasKey{}, byID))
			}
			messages.ServeMessage(response, request, principal)
		},
	)))
	return mux
}

type anthropicAliasKey struct{}

// AnthropicLogicalModel resolves only the aliases installed by the Messages listener.
func AnthropicLogicalModel(ctx context.Context, name string) string {
	aliases, _ := ctx.Value(anthropicAliasKey{}).(map[string]string)
	if model, ok := aliases[name]; ok {
		return model
	}
	return name
}

func requireAnthropicPrincipal(authenticator InferenceAuthenticator, next http.Handler) http.Handler {
	return requireAnthropicAccess(authenticator, next, false)
}

func requireAnthropicAccess(authenticator InferenceAuthenticator, next http.Handler, discovery bool) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		keys := request.Header.Values("x-api-key")
		bearer := len(request.Header.Values("Authorization")) != 0
		if (bearer && len(keys) != 0) || (!discovery && request.URL.RawQuery != "" && request.URL.RawQuery != "beta=true") || !validAnthropicBetas(request.Header.Values("anthropic-beta")) {
			writeAnthropicError(response, request, http.StatusBadRequest, "invalid_request_error", "The request headers are invalid or unsupported.")
			return
		}
		versions := request.Header.Values("anthropic-version")
		optional := discovery && !bearer && len(versions) == 0
		if !optional && (len(versions) != 1 || (versions[0] != supportedAnthropicVersion && versions[0] != "2026-10-21")) {
			writeAnthropicError(response, request, http.StatusBadRequest, "invalid_request_error", "The anthropic-version header is missing or unsupported.")
			return
		}
		var raw []byte
		if bearer {
			raw, _ = openAIBearerCredential(request.Header)
		} else if len(keys) == 1 {
			raw = []byte(keys[0])
		}
		if len(raw) == 0 || authenticator == nil {
			writeAnthropicError(response, request, http.StatusUnauthorized, "authentication_error", "Invalid API key.")
			return
		}
		principal, err := authenticator.Authenticate(request.Context(), raw)
		clear(raw)
		if err != nil {
			if errors.Is(err, apikey.ErrKeyPaused) {
				// 凭据有效但 Key 已暂停：403 明确区分，不计量不排队。
				writeAnthropicError(response, request, http.StatusForbidden, "permission_error",
					"该 API Key 已暂停 (API key is paused).")
				return
			}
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
		ctx = context.WithValue(ctx, queueAuthKey{}, authenticator)
		if !discovery && (request.URL.RawQuery != "" || len(request.Header.Values("anthropic-beta")) != 0) {
			// SDK negotiation markers are not permission to forward beta
			// payloads; inference still validates the ordinary Messages subset.
			request = request.Clone(ctx)
			request.URL.RawQuery = ""
			request.Header.Del("anthropic-beta")
		} else {
			request = request.WithContext(ctx)
		}
		next.ServeHTTP(response, request)
	})
}

func validAnthropicBetas(values []string) bool {
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 || len(values[0]) > 256 {
		return false
	}
	seen := map[string]bool{}
	for _, item := range strings.Split(values[0], ",") {
		item = strings.TrimSpace(item)
		switch item {
		case "claude-code-20250219", "mid-conversation-system-2026-04-07", "effort-2025-11-24",
			"interleaved-thinking-2025-05-14", "tool-search-tool-2025-10-19":
		default:
			return false
		}
		if seen[item] {
			return false
		}
		seen[item] = true
	}
	return true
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
