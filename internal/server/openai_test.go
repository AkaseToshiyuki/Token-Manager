package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type stubOpenAIAuthenticator struct {
	principal apikey.Principal
	err       error
	calls     int
	raw       []byte
}

func (stub *stubOpenAIAuthenticator) Authenticate(_ context.Context, raw []byte) (apikey.Principal, error) {
	stub.calls++
	stub.raw = append(stub.raw[:0], raw...)
	return stub.principal, stub.err
}

type stubOpenAIModelCatalog struct {
	models []catalog.RoutableLogicalModel
	err    error
	calls  int
	grants []string
}

type stubOpenAIChatHandler struct {
	calls     int
	principal apikey.Principal
	request   *http.Request
}

func (stub *stubOpenAIChatHandler) ServeChat(
	response http.ResponseWriter,
	request *http.Request,
	principal apikey.Principal,
) {
	stub.calls++
	stub.principal = principal
	stub.request = request
	response.WriteHeader(http.StatusAccepted)
}

func (stub *stubOpenAIModelCatalog) ListRoutableLogicalModels(
	_ context.Context,
	grants []string,
) ([]catalog.RoutableLogicalModel, error) {
	stub.calls++
	stub.grants = append(stub.grants[:0], grants...)
	return stub.models, stub.err
}

func TestOpenAIModelsAuthenticatesScopeAndReturnsSafeProjection(t *testing.T) {
	authenticator := &stubOpenAIAuthenticator{principal: apikey.Principal{
		APIKeyID: "key-internal", Scopes: []apikey.Scope{apikey.ScopeOpenAI},
		ModelGrants: []string{"logical-b", "logical-a"},
	}}
	models := &stubOpenAIModelCatalog{models: []catalog.RoutableLogicalModel{
		{ID: "logical-a", Name: "chat/a", CreatedAt: 1_725_000_123_999, ContextLength: 8192},
		{ID: "logical-b", Name: "chat/b", CreatedAt: 1_725_000_456_000},
	}}
	handler := NewOpenAIHandler(authenticator, models)
	request := httptest.NewRequest(http.MethodGet, "http://tokenmanager.test/v1/models", nil)
	request.Header.Set("Authorization", "bEaReR temporary-test-key")
	request.Header.Set("Cookie", "tm_admin_session=must-be-ignored")
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response = %d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	if authenticator.calls != 1 || string(authenticator.raw) != "temporary-test-key" {
		t.Fatalf("authentication calls/raw = %d/%q", authenticator.calls, authenticator.raw)
	}
	if models.calls != 1 || !reflect.DeepEqual(models.grants, authenticator.principal.ModelGrants) {
		t.Fatalf("model catalog calls/grants = %d/%v", models.calls, models.grants)
	}
	var body struct {
		Object string `json:"object"`
		Data   []struct {
			ID            string `json:"id"`
			Object        string `json:"object"`
			Created       int64  `json:"created"`
			OwnedBy       string `json:"owned_by"`
			ContextLength *int64 `json:"context_length"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Object != "list" || len(body.Data) != 2 || body.Data[0].ID != "chat/a" ||
		body.Data[0].Object != "model" || body.Data[0].Created != 1_725_000_123 ||
		body.Data[0].OwnedBy != "tokenmanager" || body.Data[0].ContextLength == nil || *body.Data[0].ContextLength != 8192 ||
		body.Data[1].ContextLength != nil || strings.Count(response.Body.String(), `"context_length"`) != 1 {
		t.Fatalf("models response = %+v", body)
	}
	for _, forbidden := range []string{"logical-a", "logical-b", "key-internal", "Backend", "localhost"} {
		if strings.Contains(response.Body.String(), forbidden) {
			t.Fatalf("response leaked %q: %s", forbidden, response.Body.String())
		}
	}
}

func TestOpenAIModelsRejectsCredentialHeaderVariantsBeforeReadingBody(t *testing.T) {
	tests := []struct {
		name      string
		headers   func(http.Header)
		wantCalls int
	}{
		{name: "missing", headers: func(http.Header) {}},
		{name: "admin cookie only", headers: func(header http.Header) { header.Set("Cookie", "tm_admin_session=admin") }},
		{name: "wrong scheme", headers: func(header http.Header) { header.Set("Authorization", "Basic abc") }},
		{name: "tab separator", headers: func(header http.Header) { header.Set("Authorization", "Bearer\tabc") }},
		{name: "duplicate", headers: func(header http.Header) {
			header.Add("Authorization", "Bearer first")
			header.Add("Authorization", "Bearer second")
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			authenticator := &stubOpenAIAuthenticator{}
			models := &stubOpenAIModelCatalog{}
			body := &trackingReadCloser{}
			request := httptest.NewRequest(http.MethodGet, "http://tokenmanager.test/v1/models?api_key=query-secret", nil)
			request.Body = body
			test.headers(request.Header)
			response := httptest.NewRecorder()
			NewOpenAIHandler(authenticator, models).ServeHTTP(response, request)

			assertOpenAIError(t, response, http.StatusUnauthorized, "invalid_api_key")
			if response.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("WWW-Authenticate = %q", response.Header().Get("WWW-Authenticate"))
			}
			if body.read || authenticator.calls != test.wantCalls || models.calls != 0 {
				t.Fatalf("body/auth/models = %v/%d/%d", body.read, authenticator.calls, models.calls)
			}
			if strings.Contains(response.Body.String(), "query-secret") {
				t.Fatalf("response leaked query credential: %s", response.Body.String())
			}
		})
	}
}

func TestOpenAIModelsUsesUniformInvalidKeyAndSeparateScopeErrors(t *testing.T) {
	t.Run("paused key", func(t *testing.T) {
		// 凭据有效但 Key 已暂停：403 key_paused 明确区分，不进入下游。
		authenticator := &stubOpenAIAuthenticator{err: apikey.ErrKeyPaused}
		models := &stubOpenAIModelCatalog{}
		response := serveOpenAIModels(authenticator, models, "Bearer paused-key")
		assertOpenAIError(t, response, http.StatusForbidden, "key_paused")
		if response.Header().Get("WWW-Authenticate") != "" || models.calls != 0 {
			t.Fatalf("paused response headers=%v model calls=%d", response.Header(), models.calls)
		}
	})
	t.Run("unknown key", func(t *testing.T) {
		authenticator := &stubOpenAIAuthenticator{err: apikey.ErrInvalidAPIKey}
		models := &stubOpenAIModelCatalog{}
		response := serveOpenAIModels(authenticator, models, "Bearer unknown-key")
		assertOpenAIError(t, response, http.StatusUnauthorized, "invalid_api_key")
		if authenticator.calls != 1 || models.calls != 0 {
			t.Fatalf("calls = auth %d models %d", authenticator.calls, models.calls)
		}
	})

	t.Run("scope denied", func(t *testing.T) {
		authenticator := &stubOpenAIAuthenticator{principal: apikey.Principal{
			Scopes: []apikey.Scope{apikey.ScopeClaude}, ModelGrants: []string{"logical-a"},
		}}
		models := &stubOpenAIModelCatalog{}
		response := serveOpenAIModels(authenticator, models, "Bearer valid-key")
		assertOpenAIError(t, response, http.StatusForbidden, "scope_denied")
		if response.Header().Get("WWW-Authenticate") != "" || models.calls != 0 {
			t.Fatalf("scope response headers=%v model calls=%d", response.Header(), models.calls)
		}
	})

	t.Run("empty grants", func(t *testing.T) {
		authenticator := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeOpenAI}}}
		models := &stubOpenAIModelCatalog{models: []catalog.RoutableLogicalModel{}}
		response := serveOpenAIModels(authenticator, models, "Bearer valid-key")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"data":[]`) {
			t.Fatalf("empty grant response = %d %s", response.Code, response.Body.String())
		}
	})
}

func TestOpenAIModelsMapsOperationalFailuresWithoutLeakingDetails(t *testing.T) {
	secretFailure := errors.New("database contains secret detail")
	for name, test := range map[string]struct {
		authenticator *stubOpenAIAuthenticator
		models        *stubOpenAIModelCatalog
	}{
		"authenticator": {
			authenticator: &stubOpenAIAuthenticator{err: secretFailure},
			models:        &stubOpenAIModelCatalog{},
		},
		"catalog": {
			authenticator: &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeOpenAI}}},
			models:        &stubOpenAIModelCatalog{err: secretFailure},
		},
	} {
		t.Run(name, func(t *testing.T) {
			response := serveOpenAIModels(test.authenticator, test.models, "Bearer valid-key")
			assertOpenAIError(t, response, http.StatusInternalServerError, "internal_error")
			if strings.Contains(response.Body.String(), secretFailure.Error()) {
				t.Fatalf("response leaked internal error: %s", response.Body.String())
			}
		})
	}
}

func TestOpenAIChatPlaceholderAuthenticatesBeforeReturningNotImplemented(t *testing.T) {
	authenticator := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeOpenAI}}}
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", nil)
	request.Header.Set("Authorization", "Bearer valid-key")
	response := httptest.NewRecorder()
	NewOpenAIHandler(authenticator, &stubOpenAIModelCatalog{}).ServeHTTP(response, request)
	assertOpenAIError(t, response, http.StatusNotImplemented, "not_implemented")
	if authenticator.calls != 1 {
		t.Fatalf("authentication calls = %d", authenticator.calls)
	}
}

func TestOpenAIChatAuthenticatesAndPassesPrincipalToProxy(t *testing.T) {
	principal := apikey.Principal{
		APIKeyID: "key-1", Priority: 2, Scopes: []apikey.Scope{apikey.ScopeOpenAI},
		ModelGrants: []string{"logical-1"},
	}
	authenticator := &stubOpenAIAuthenticator{principal: principal}
	chats := &stubOpenAIChatHandler{}
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", strings.NewReader(`{"model":"chat"}`))
	request.Header.Set("Authorization", "Bearer valid-key")
	response := httptest.NewRecorder()
	NewOpenAIHandler(authenticator, &stubOpenAIModelCatalog{}, chats).ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || chats.calls != 1 || !reflect.DeepEqual(chats.principal, principal) || chats.request == nil {
		t.Fatalf("response=%d chat calls/principal/request=%d/%+v/%v", response.Code, chats.calls, chats.principal, chats.request)
	}

	deniedBody := &trackingReadCloser{}
	denied := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/chat/completions", nil)
	denied.Body = deniedBody
	deniedResponse := httptest.NewRecorder()
	NewOpenAIHandler(authenticator, &stubOpenAIModelCatalog{}, chats).ServeHTTP(deniedResponse, denied)
	assertOpenAIError(t, deniedResponse, http.StatusUnauthorized, "invalid_api_key")
	if deniedBody.read || chats.calls != 1 {
		t.Fatalf("unauthorized body/chat = %v/%d", deniedBody.read, chats.calls)
	}
}

type trackingReadCloser struct {
	read bool
}

func (body *trackingReadCloser) Read([]byte) (int, error) {
	body.read = true
	return 0, errors.New("body must not be read")
}

func (*trackingReadCloser) Close() error { return nil }

func serveOpenAIModels(
	authenticator *stubOpenAIAuthenticator,
	models *stubOpenAIModelCatalog,
	authorization string,
) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "http://tokenmanager.test/v1/models", nil)
	request.Header.Set("Authorization", authorization)
	response := httptest.NewRecorder()
	NewOpenAIHandler(authenticator, models).ServeHTTP(response, request)
	return response
}

func assertOpenAIError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response = %d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != code {
		t.Fatalf("error code = %q, want %q: %s", body.Error.Code, code, response.Body.String())
	}
}

var _ io.ReadCloser = (*trackingReadCloser)(nil)

type statsStub struct {
	stubOpenAIChatHandler
	key, model string
}

func (s *statsStub) ModelStats(_ context.Context, key, model string) (metering.ModelStats, error) {
	s.key, s.model = key, model
	return metering.ModelStats{}, nil
}
func TestModelSpeedAccess(t *testing.T) {
	auth := &stubOpenAIAuthenticator{principal: apikey.Principal{APIKeyID: "self", Scopes: []apikey.Scope{apikey.ScopeOpenAI}, ModelGrants: []string{"id"}}}
	catalogStub := &stubOpenAIModelCatalog{models: []catalog.RoutableLogicalModel{{Name: "known", ID: "id", ContextLength: 8192}}}
	s := &statsStub{}
	h := NewOpenAIHandler(auth, catalogStub, s)
	for _, tt := range []struct {
		path, key string
		status    int
	}{{"known", "", 401}, {"hidden", "key", 404}, {"known&api_key_id=other", "key", 400}, {"known", "key", 200}} {
		r := httptest.NewRequest("GET", "/v1/stats?model="+tt.path, nil)
		r.AddCookie(&http.Cookie{Name: "tm_admin_session", Value: "test"})
		if tt.key != "" {
			r.Header.Set("Authorization", "Bearer "+tt.key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.status {
			t.Fatalf("code %d", w.Code)
		}
		if tt.status == 200 && (s.key != "self" || s.model != "id" || !strings.Contains(w.Body.String(), `"context_length":8192`) || !strings.Contains(w.Body.String(), `"average_output_tps_milli":null`)) {
			t.Fatal("incorrect scoped statistics")
		}
	}
}

func TestOpenAIModelDetailUsesOnlyVisibleNames(t *testing.T) {
	auth := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeOpenAI}, ModelGrants: []string{"internal-id"}}}
	models := &stubOpenAIModelCatalog{models: []catalog.RoutableLogicalModel{{ID: "internal-id", Name: "chat/a", CreatedAt: 123456, FullReasoningEffort: true, ContextLength: 8192, SupportsVision: true, SupportsVideo: true}}}
	handler := NewOpenAIHandler(auth, models)
	get := func(path string, withKey bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/v1/models/"+path, nil)
		if withKey {
			req.Header.Set("Authorization", "Bearer test-fixture")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	assertOpenAIError(t, get("chat/a", false), 401, "invalid_api_key")
	if models.calls != 0 {
		t.Fatal("unauthenticated catalog read")
	}
	for _, name := range []string{"chat/a", "chat%2Fa"} {
		w := get(name, true)
		var got openAIModel
		want := openAIModel{ReasoningEfforts: []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, ID: "chat/a", Created: 123, Object: "model", OwnedBy: "tokenmanager", ContextLength: 8192, SupportsVision: true, SupportsVideo: true}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) || strings.Contains(w.Body.String(), "internal-id") || !reflect.DeepEqual(models.grants, auth.principal.ModelGrants) {
			t.Errorf("detail %q: %d %s", name, w.Code, w.Body)
		}
	}
	for _, name := range []string{"", "internal-id", "Chat/a", "chat%252Fa", "missing"} {
		assertOpenAIError(t, get(name, true), 404, "model_not_found")
	}
	models.models = nil
	assertOpenAIError(t, get("chat/a", true), 404, "model_not_found")
	models.err = errors.New("catalog unavailable")
	assertOpenAIError(t, get("chat/a", true), 500, "internal_error")
	auth.principal.Scopes = nil
	assertOpenAIError(t, get("chat/a", true), 403, "scope_denied")
}
