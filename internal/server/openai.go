package server

import (
	"context"
	"errors"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"net/http"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type InferenceAuthenticator interface {
	Authenticate(context.Context, []byte) (apikey.Principal, error)
}

type OpenAIAuthenticator = InferenceAuthenticator

type InferenceModelCatalog interface {
	ListRoutableLogicalModels(context.Context, []string) ([]catalog.RoutableLogicalModel, error)
}

type OpenAIChatHandler interface {
	ServeChat(http.ResponseWriter, *http.Request, apikey.Principal)
}

type openAIResponsesHandler interface {
	ServeResponses(http.ResponseWriter, *http.Request, apikey.Principal)
}

type inferencePrincipalKey struct{}

// NewOpenAIHandler exposes the OpenAI-compatible inference security domain.
// Every implemented or placeholder inference route performs API Key and scope
// authentication before any handler can inspect a request body.
func NewOpenAIHandler(
	authenticator OpenAIAuthenticator,
	models InferenceModelCatalog,
	chatHandlers ...OpenAIChatHandler,
) http.Handler {
	var chats OpenAIChatHandler
	if len(chatHandlers) > 0 {
		chats = chatHandlers[0]
	}
	mux := http.NewServeMux()
	registerMetrics(mux, authenticator, apikey.ScopeOpenAI, chats)
	mux.Handle("GET /v1/queue", requireOpenAIPrincipal(authenticator, queueHandler(chats, "openai", inferencePrincipalKey{})))
	const detail = "GET /v1/models/{name...}"
	discovery := requireOpenAIPrincipal(authenticator, http.HandlerFunc(
		func(response http.ResponseWriter, request *http.Request) {
			principal, ok := request.Context().Value(inferencePrincipalKey{}).(apikey.Principal)
			if !ok || models == nil {
				writeOpenAIError(response, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
				return
			}
			routable, err := models.ListRoutableLogicalModels(request.Context(), principal.ModelGrants)
			if err != nil {
				writeOpenAIError(response, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
				return
			}
			if request.Pattern == detail {
				name := request.PathValue("name")
				for _, model := range routable {
					if model.Name == name {
						writeJSON(response, http.StatusOK, publicModel(model))
						return
					}
				}
				writeOpenAIError(response, http.StatusNotFound, "model_not_found", "Model not found.")
				return
			}
			data := make([]openAIModel, len(routable))
			for index, model := range routable {
				data[index] = publicModel(model)
			}
			writeJSON(response, http.StatusOK, openAIModelList{Object: "list", Data: data})
		},
	))
	mux.Handle("GET /v1/models", discovery)
	mux.Handle(detail, discovery)
	mux.Handle("POST /v1/chat/completions", requireOpenAIPrincipal(authenticator, http.HandlerFunc(
		func(response http.ResponseWriter, request *http.Request) {
			principal, ok := request.Context().Value(inferencePrincipalKey{}).(apikey.Principal)
			if !ok {
				writeOpenAIError(response, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
				return
			}
			if chats == nil {
				writeOpenAIError(response, http.StatusNotImplemented, "not_implemented", "Chat Completions is not implemented yet.")
				return
			}
			chats.ServeChat(response, request, principal)
		},
	)))
	mux.Handle("POST /v1/responses", requireOpenAIPrincipal(authenticator, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := r.Context().Value(inferencePrincipalKey{}).(apikey.Principal)
		handler, implemented := chats.(openAIResponsesHandler)
		if !ok || !implemented {
			writeOpenAIError(w, http.StatusNotImplemented, "not_implemented", "Responses is not available.")
			return
		}
		handler.ServeResponses(w, r, p)
	})))
	mux.Handle("GET /v1/stats", requireOpenAIPrincipal(authenticator, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := r.Context().Value(inferencePrincipalKey{}).(apikey.Principal)
		query := r.URL.Query()
		name := query.Get("model")
		if len(query) != 1 || len(query["model"]) != 1 || len(name) == 0 || len(name) > 128 {
			writeOpenAIError(w, 400, "validation_failed", "Provide one logical model.")
			return
		}
		reader, ok := chats.(interface {
			ModelStats(context.Context, string, string) (metering.ModelStats, error)
		})
		if !ok || models == nil {
			writeOpenAIError(w, 503, "stats_unavailable", "Statistics are unavailable.")
			return
		}
		list, err := models.ListRoutableLogicalModels(r.Context(), principal.ModelGrants)
		if err == nil {
			for _, m := range list {
				if m.Name != name {
					continue
				}
				var stats metering.ModelStats
				stats, err = reader.ModelStats(r.Context(), principal.APIKeyID, m.ID)
				if err != nil {
					break
				}
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, 200, struct {
					Model         string `json:"model"`
					ContextLength int64  `json:"context_length,omitempty"`
					metering.ModelStats
				}{m.Name, m.ContextLength, stats})
				return
			}
			if err == nil {
				writeOpenAIError(w, 404, "model_not_found", "Model not found.")
				return
			}
		}
		writeOpenAIError(w, 503, "stats_unavailable", "Statistics are unavailable.")
	})))
	return mux
}

type openAIModelList struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

func publicModel(model catalog.RoutableLogicalModel) openAIModel {
	m := openAIModel{
		ID: model.Name, Object: "model", Created: model.CreatedAt / 1000, OwnedBy: "tokenmanager",
		ContextLength: model.ContextLength, SupportsVision: model.SupportsVision, SupportsVideo: model.SupportsVideo,
	}
	if model.FullReasoningEffort {
		m.ReasoningEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	}
	return m
}

type openAIModel struct {
	ReasoningEfforts []string `json:"reasoning_efforts,omitempty"`
	SupportsVideo    bool     `json:"supports_video,omitempty"`
	SupportsVision   bool     `json:"supports_vision,omitempty"`
	ID               string   `json:"id"`
	Object           string   `json:"object"`
	Created          int64    `json:"created"`
	OwnedBy          string   `json:"owned_by"`
	ContextLength    int64    `json:"context_length,omitempty"`
}

func requireOpenAIPrincipal(authenticator OpenAIAuthenticator, next http.Handler) http.Handler {
	return requireBearerScope(authenticator, apikey.ScopeOpenAI, next)
}

func requireBearerScope(authenticator InferenceAuthenticator, scope apikey.Scope, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		raw, ok := openAIBearerCredential(request.Header)
		if !ok || authenticator == nil {
			writeInvalidAPIKey(response)
			return
		}
		principal, err := authenticator.Authenticate(request.Context(), raw)
		clear(raw)
		if err != nil {
			if errors.Is(err, apikey.ErrKeyPaused) {
				// 凭据有效但 Key 已暂停：403 明确区分，不计量不排队。
				writeOpenAIError(response, http.StatusForbidden, "key_paused",
					"该 API Key 已暂停 (API key is paused).")
				return
			}
			if errors.Is(err, apikey.ErrInvalidAPIKey) {
				writeInvalidAPIKey(response)
				return
			}
			writeOpenAIError(response, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
			return
		}
		if !principalHasScope(principal, scope) {
			writeOpenAIError(response, http.StatusForbidden, "scope_denied", "API key is not authorized for this listener.")
			return
		}
		ctx := context.WithValue(request.Context(), inferencePrincipalKey{}, principal)
		next.ServeHTTP(response, request.WithContext(context.WithValue(ctx, queueAuthKey{}, authenticator)))
	})
}

func openAIBearerCredential(header http.Header) ([]byte, bool) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return nil, false
	}
	scheme, token, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return nil, false
	}
	return []byte(token), true
}

func principalHasScope(principal apikey.Principal, expected apikey.Scope) bool {
	for _, scope := range principal.Scopes {
		if scope == expected {
			return true
		}
	}
	return false
}

func writeInvalidAPIKey(response http.ResponseWriter) {
	response.Header().Set("WWW-Authenticate", "Bearer")
	writeOpenAIError(response, http.StatusUnauthorized, "invalid_api_key", "Invalid API key.")
}

func writeOpenAIError(response http.ResponseWriter, status int, code, message string) {
	errorType := "invalid_request_error"
	if status >= http.StatusInternalServerError && status != http.StatusNotImplemented {
		errorType = "server_error"
	}
	writeJSON(response, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errorType,
			"param":   nil,
			"code":    code,
		},
	})
}
