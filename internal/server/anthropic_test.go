package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

type stubAnthropicMessageHandler struct {
	calls     int
	principal apikey.Principal
}

func (stub *stubAnthropicMessageHandler) ServeMessage(
	response http.ResponseWriter,
	_ *http.Request,
	principal apikey.Principal,
) {
	stub.calls++
	stub.principal = principal
	response.WriteHeader(http.StatusAccepted)
}

func TestAnthropicMessagesAuthenticatesVersionScopeAndPrincipal(t *testing.T) {
	principal := apikey.Principal{
		APIKeyID: "key-1", Priority: 3, Scopes: []apikey.Scope{apikey.ScopeClaude},
		ModelGrants: []string{"logical-1"},
	}
	authenticator := &stubOpenAIAuthenticator{principal: principal}
	messages := &stubAnthropicMessageHandler{}
	request := validAnthropicRequest(strings.NewReader(`{"model":"chat"}`))
	response := httptest.NewRecorder()
	NewAnthropicHandler(authenticator, nil, messages).ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || authenticator.calls != 1 || string(authenticator.raw) != "temporary-test-key" ||
		messages.calls != 1 || !reflect.DeepEqual(messages.principal, principal) {
		t.Fatalf("response/auth/messages/principal=%d/%d/%d/%+v", response.Code, authenticator.calls, messages.calls, messages.principal)
	}

	placeholder := httptest.NewRecorder()
	NewAnthropicHandler(authenticator, nil, nil).ServeHTTP(placeholder, validAnthropicRequest(nil))
	assertAnthropicError(t, placeholder, http.StatusNotImplemented, "not_implemented_error")
}

func TestAnthropicSDKNegotiationDoesNotReachInference(t *testing.T) {
	var calls int
	h := requireAnthropicPrincipal(&stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeClaude}}}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.RawQuery != "" || len(r.Header.Values("anthropic-beta")) != 0 {
			t.Error("negotiation markers forwarded")
		}
	}))
	r := validAnthropicRequest(nil)
	r.URL.RawQuery = "beta=true"
	r.Header.Set("anthropic-beta", "claude-code-20250219,mid-conversation-system-2026-04-07,effort-2025-11-24")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if calls != 1 || r.URL.RawQuery != "beta=true" || r.Header.Get("anthropic-beta") == "" {
		t.Error("request not accepted or caller's metadata mutated")
	}
}

func TestAnthropicMessagesRejectsHeadersBeforeReadingBody(t *testing.T) {
	tests := map[string]struct {
		mutate func(*http.Request)
		status int
		code   string
	}{
		"missing version":   {mutate: func(request *http.Request) { request.Header.Del("anthropic-version") }, status: 400, code: "invalid_request_error"},
		"wrong version":     {mutate: func(request *http.Request) { request.Header.Set("anthropic-version", "2099-01-01") }, status: 400, code: "invalid_request_error"},
		"duplicate version": {mutate: func(request *http.Request) { request.Header.Add("anthropic-version", supportedAnthropicVersion) }, status: 400, code: "invalid_request_error"},
		"query":             {mutate: func(request *http.Request) { request.URL.RawQuery = "api_key=secret" }, status: 400, code: "invalid_request_error"},
		"authorization":     {mutate: func(request *http.Request) { request.Header.Set("Authorization", "Bearer secret") }, status: 400, code: "invalid_request_error"},
		"beta":              {mutate: func(request *http.Request) { request.Header.Set("anthropic-beta", "future") }, status: 400, code: "invalid_request_error"},
		"mixed beta":        {mutate: func(r *http.Request) { r.Header.Set("anthropic-beta", "claude-code-20250219,future") }, status: 400, code: "invalid_request_error"},
		"duplicate beta":    {mutate: func(r *http.Request) { r.Header.Set("anthropic-beta", "claude-code-20250219,claude-code-20250219") }, status: 400, code: "invalid_request_error"},
		"repeated beta header": {mutate: func(r *http.Request) {
			r.Header.Add("anthropic-beta", "claude-code-20250219")
			r.Header.Add("anthropic-beta", "effort-2025-11-24")
		}, status: 400, code: "invalid_request_error"},
		"mixed query":   {mutate: func(r *http.Request) { r.URL.RawQuery = "beta=true&key=x" }, status: 400, code: "invalid_request_error"},
		"missing key":   {mutate: func(request *http.Request) { request.Header.Del("x-api-key") }, status: 401, code: "authentication_error"},
		"duplicate key": {mutate: func(request *http.Request) { request.Header.Add("x-api-key", "second") }, status: 401, code: "authentication_error"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			authenticator := &stubOpenAIAuthenticator{}
			messages := &stubAnthropicMessageHandler{}
			body := &trackingReadCloser{}
			request := validAnthropicRequest(nil)
			request.Body = body
			test.mutate(request)
			response := httptest.NewRecorder()
			NewAnthropicHandler(authenticator, nil, messages).ServeHTTP(response, request)
			assertAnthropicError(t, response, test.status, test.code)
			if body.read || authenticator.calls != 0 || messages.calls != 0 {
				t.Fatalf("body/auth/messages=%v/%d/%d", body.read, authenticator.calls, messages.calls)
			}
		})
	}
}

func TestAnthropicMessagesUsesUniformAuthenticationAndSeparateScopeErrors(t *testing.T) {
	invalid := &stubOpenAIAuthenticator{err: apikey.ErrInvalidAPIKey}
	response := httptest.NewRecorder()
	NewAnthropicHandler(invalid, nil, nil).ServeHTTP(response, validAnthropicRequest(nil))
	assertAnthropicError(t, response, http.StatusUnauthorized, "authentication_error")

	paused := &stubOpenAIAuthenticator{err: apikey.ErrKeyPaused}
	response = httptest.NewRecorder()
	NewAnthropicHandler(paused, nil, nil).ServeHTTP(response, validAnthropicRequest(nil))
	assertAnthropicError(t, response, http.StatusForbidden, "permission_error")

	wrongScope := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeOpenAI}}}
	response = httptest.NewRecorder()
	NewAnthropicHandler(wrongScope, nil, nil).ServeHTTP(response, validAnthropicRequest(nil))
	assertAnthropicError(t, response, http.StatusForbidden, "permission_error")
}

func TestAnthropicErrorCarriesMiddlewareRequestIDWithoutSecrets(t *testing.T) {
	handler := RequestMiddleware("anthropic", nil, NewAnthropicHandler(nil, nil, nil))
	request := validAnthropicRequest(nil)
	request.Header.Set("X-Request-ID", "client-request-1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	assertAnthropicError(t, response, http.StatusUnauthorized, "authentication_error")
	if response.Header().Get("request-id") != "client-request-1" || !strings.Contains(response.Body.String(), `"request_id":"client-request-1"`) ||
		strings.Contains(response.Body.String(), "temporary-test-key") {
		t.Fatalf("response headers=%v body=%s", response.Header(), response.Body.String())
	}
}

func validAnthropicRequest(body io.Reader) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/messages", body)
	request.Header.Set("anthropic-version", supportedAnthropicVersion)
	request.Header.Set("x-api-key", "temporary-test-key")
	return request
}

func assertAnthropicError(t *testing.T, response *httptest.ResponseRecorder, status int, errorType string) {
	t.Helper()
	if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	var body struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Type != "error" || body.Error.Type != errorType {
		t.Fatalf("error body=%s err=%v", response.Body.String(), err)
	}
}
