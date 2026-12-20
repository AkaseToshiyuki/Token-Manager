package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
)

func TestAnthropicModels(t *testing.T) {
	const alias = "claude-compat@xulab-flash"
	auth := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeClaude}, ModelGrants: []string{"private-1", "private-2", "private-3"}}}
	models := &stubOpenAIModelCatalog{models: []catalog.RoutableLogicalModel{
		{ID: "private-1", Name: "alpha/test", CreatedAt: 1000},
		{ID: "private-2", Name: "DeepSeek-Flash", CreatedAt: 2250, ContextLength: 481280},
		{ID: "private-3", Name: "z", CreatedAt: 1000},
	}}
	h := NewAnthropicHandler(auth, models, nil, config.Default().Listeners.Anthropic.ModelAliases...)
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/models"+path, nil)
		r.Header.Set("x-api-key", "fixture")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), "private-") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unsafe response for %s", path)
		}
		return w
	}
	for _, tc := range []struct {
		q    string
		ids  []string
		more bool
	}{
		{"", []string{alias, "alpha/test", "z"}, false},
		{"?beta=true&limit=1", []string{alias}, true},
		{"?after_id=claude-compat%40xulab-flash&limit=1", []string{"alpha/test"}, true},
		{"?before_id=z&limit=1", []string{"alpha/test"}, true},
		{"?before_id=alpha%2Ftest&limit=2", []string{alias}, false},
		{"?after_id=z", nil, false},
		{"?before_id=" + alias, nil, false},
		{"?lifecycle%5B%5D=deprecated", nil, false},
		{"?lifecycle[]=retired&lifecycle[]=active&limit=1000", []string{alias, "alpha/test", "z"}, false},
	} {
		w := get(tc.q)
		var page anthropicModelList
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Data == nil || len(page.Data) != len(tc.ids) || page.HasMore != tc.more {
			t.Fatalf("%s %d %s", tc.q, w.Code, w.Body)
		}
		for i, id := range tc.ids {
			if page.Data[i].ID != id || page.Data[i].Type != "model" {
				t.Fatalf("unexpected item: %+v", page.Data[i])
			}
		}
		if len(tc.ids) == 0 {
			if page.FirstID != nil || page.LastID != nil {
				t.Error("cursor on empty page")
			}
		} else if page.FirstID == nil || *page.FirstID != tc.ids[0] || page.LastID == nil || *page.LastID != tc.ids[len(tc.ids)-1] {
			t.Errorf("wrong cursors for %s", tc.q)
		}
	}
	if !slices.Equal(models.grants, auth.principal.ModelGrants) || auth.calls != models.calls {
		t.Error("not a single scoped query per request")
	}
	for _, path := range []string{"/DeepSeek-Flash", "/claude-compat%40xulab-flash", "/" + alias} {
		w := get(path)
		var m map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &m) != nil || m["id"] != alias || m["display_name"] != "DeepSeek-Flash" || m["created_at"] != "1970-01-01T00:00:02.25Z" || m["max_input_tokens"] != 481280.0 || m["max_tokens"] != nil || m["capabilities"] != nil {
			t.Errorf("unexpected detail %s", w.Body)
		}
	}
	for _, path := range []string{"/alpha/test", "/alpha%2Ftest"} {
		if w := get(path); w.Code != 200 || !strings.Contains(w.Body.String(), `"max_input_tokens":null`) {
			t.Errorf("unknown window %s", w.Body)
		}
	}
	for _, q := range []string{"?api_key=x", "?limit=0", "?limit=1001", "?limit=-1", "?limit=1&limit=2", "?limit=abc", "?before_id=z&after_id=z", "?before_id=", "?after_id=hidden", "?after_id=DeepSeek-Flash", "?beta=false", "?lifecycle[]=other", "?limit=%zz", "/z?limit=2"} {
		assertAnthropicError(t, get(q), 400, "invalid_request_error")
	}
	models.models = nil
	for _, path := range []string{"/unknown", "/DeepSeek-Flash", "/" + alias, "/"} {
		assertAnthropicError(t, get(path), 404, "not_found_error")
	}
	if w := get(""); w.Code != 200 || !strings.Contains(w.Body.String(), `"data":[]`) {
		t.Fatal("empty catalog")
	}
	models.err = errors.New("private-error")
	assertAnthropicError(t, get(""), 500, "api_error")
}

func TestAnthropicModelsCredentialBoundary(t *testing.T) {
	for name, tc := range map[string]struct {
		header http.Header
		scope  apikey.Scope
		err    error
		status int
		kind   string
	}{
		"no key":      {status: 401, kind: "authentication_error"},
		"bad key":     {header: http.Header{"X-Api-Key": {"fixture"}}, err: apikey.ErrInvalidAPIKey, status: 401, kind: "authentication_error"},
		"paused":      {header: http.Header{"X-Api-Key": {"fixture"}}, err: apikey.ErrKeyPaused, status: 403, kind: "permission_error"},
		"openai only": {header: http.Header{"X-Api-Key": {"fixture"}}, scope: apikey.ScopeOpenAI, status: 403, kind: "permission_error"},
		"mixed":       {header: http.Header{"Authorization": {"Bearer other"}, "X-Api-Key": {"fixture"}}, scope: apikey.ScopeClaude, status: 400, kind: "invalid_request_error"},
		"version":     {header: http.Header{"Anthropic-Version": {"bad"}, "X-Api-Key": {"fixture"}}, scope: apikey.ScopeClaude, status: 400, kind: "invalid_request_error"},
		"duplicate":   {header: http.Header{"X-Api-Key": {"a", "b"}}, scope: apikey.ScopeClaude, status: 401, kind: "authentication_error"},
	} {
		t.Run(name, func(t *testing.T) {
			models := &stubOpenAIModelCatalog{}
			h := NewAnthropicHandler(&stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{tc.scope}}, err: tc.err}, models, nil)
			for _, path := range []string{"/v1/models", "/v1/models/DeepSeek-Flash"} {
				r := httptest.NewRequest("GET", path, nil)
				for k, v := range tc.header {
					r.Header[k] = v
				}
				r.Header.Set("Cookie", "admin=fixture")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				assertAnthropicError(t, w, tc.status, tc.kind)
				if models.calls != 0 {
					t.Error("catalog accessed without Claude scope")
				}
			}
		})
	}
}

func TestClaudeBearerRequiresVersionAndScope(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		auth          []string
		scope         apikey.Scope
		code          int
	}{
		{"desktop", "2023-06-01", []string{"Bearer fixture"}, apikey.ScopeClaude, 200},
		{"sdk", "2026-10-21", []string{"Bearer fixture"}, apikey.ScopeClaude, 200},
		{"wrong scope", "2026-10-21", []string{"Bearer fixture"}, apikey.ScopeOpenAI, 403},
		{"version missing", "", []string{"Bearer fixture"}, apikey.ScopeClaude, 400},
		{"unsupported version", "2020-01-01", []string{"Bearer fixture"}, apikey.ScopeClaude, 400},
		{"multiple", "2026-10-21", []string{"Bearer fixture", "Bearer fixture"}, apikey.ScopeClaude, 401},
		{"wrong scheme", "2023-06-01", []string{"Basic fixture"}, apikey.ScopeClaude, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{tc.scope}}}
			catalog := &stubOpenAIModelCatalog{}
			h := NewAnthropicHandler(auth, catalog, nil)
			r := httptest.NewRequest("GET", "/v1/models?limit=1000", nil)
			if tc.version != "" {
				r.Header.Set("anthropic-version", tc.version)
			}
			r.Header["Authorization"] = tc.auth
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code || tc.code != 200 && catalog.calls != 0 {
				t.Fatalf("response %d, catalog calls %d", w.Code, catalog.calls)
			}
			if tc.code == 200 && (catalog.calls != 1 || auth.calls != 1 || string(auth.raw) != "fixture") {
				t.Error("wrong authentication")
			}
		})
	}
}
