package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type InferenceAuthenticator interface {
	Authenticate(context.Context, []byte) (apikey.Principal, error)
}

type OpenAIAuthenticator = InferenceAuthenticator

type OpenAIModelCatalog interface {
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
	models OpenAIModelCatalog,
	chatHandlers ...OpenAIChatHandler,
) http.Handler {
	var chats OpenAIChatHandler
	if len(chatHandlers) > 0 {
		chats = chatHandlers[0]
	}
	mux := http.NewServeMux()
	mux.Handle("GET /v1/models", requireOpenAIPrincipal(authenticator, http.HandlerFunc(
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
			data := make([]openAIModel, len(routable))
			for index, model := range routable {
				data[index] = openAIModel{
					ID: model.Name, Object: "model", Created: model.CreatedAt / 1000, OwnedBy: "tokenmanager",
					ContextLength: model.ContextLength,
				}
			}
			writeJSON(response, http.StatusOK, openAIModelList{Object: "list", Data: data})
		},
	)))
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
	return mux
}

type openAIModelList struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

type openAIModel struct {
	ID            string `json:"id"`
	Object        string `json:"object"`
	Created       int64  `json:"created"`
	OwnedBy       string `json:"owned_by"`
	ContextLength int64  `json:"context_length,omitempty"`
}

func requireOpenAIPrincipal(authenticator OpenAIAuthenticator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		raw, ok := openAIBearerCredential(request.Header)
		if !ok || authenticator == nil {
			writeInvalidAPIKey(response)
			return
		}
		principal, err := authenticator.Authenticate(request.Context(), raw)
		clear(raw)
		if err != nil {
			if errors.Is(err, apikey.ErrInvalidAPIKey) {
				writeInvalidAPIKey(response)
				return
			}
			writeOpenAIError(response, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
			return
		}
		if !principalHasScope(principal, apikey.ScopeOpenAI) {
			writeOpenAIError(response, http.StatusForbidden, "scope_denied", "API key is not authorized for the OpenAI API.")
			return
		}
		ctx := context.WithValue(request.Context(), inferencePrincipalKey{}, principal)
		next.ServeHTTP(response, request.WithContext(ctx))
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
