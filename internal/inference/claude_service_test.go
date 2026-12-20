package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

func TestServiceProxiesClaudeJSONThroughSharedDispatch(t *testing.T) {
	var upstreamBody struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	var authorization string
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		authorization = request.Header.Get("Authorization")
		if err := json.NewDecoder(request.Body).Decode(&upstreamBody); err != nil {
			t.Error(err)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(response, `{"id":"chatcmpl-1","model":"physical-secret","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	defer upstream.Close()
	fake := inferenceCatalogForURL(upstream.URL)
	fake.credential = []byte("upstream-test-token")
	service, err := NewService(fake, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveClaudeMessage(service, apikey.Principal{Priority: 2, ModelGrants: []string{"logical-1"}},
		`{"model":"logical/chat","max_tokens":128,"system":"be concise","messages":[{"role":"user","content":"hello"}]}`)
	if response.Code != http.StatusOK || authorization != "Bearer upstream-test-token" || upstreamBody.Model != "physical/model" ||
		upstreamBody.MaxTokens != 128 || len(upstreamBody.Messages) != 2 || upstreamBody.Messages[0].Role != "system" {
		t.Fatalf("response=%d body=%s auth=%q upstream=%+v", response.Code, response.Body.String(), authorization, upstreamBody)
	}
	if !strings.Contains(response.Body.String(), `"type":"message"`) || !strings.Contains(response.Body.String(), `"model":"logical/chat"`) ||
		strings.Contains(response.Body.String(), "physical-secret") {
		t.Fatalf("Claude response = %s", response.Body.String())
	}
}

func TestServiceProxiesClaudeNamedSSE(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(response, "data: {\"id\":\"x\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n")
		_, _ = io.WriteString(response, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"completion_tokens\":1}}\n\n")
		_, _ = io.WriteString(response, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveClaudeMessage(service, apikey.Principal{ModelGrants: []string{"logical-1"}},
		`{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"stream":true}`)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/event-stream" ||
		!strings.Contains(response.Body.String(), "event: message_start") || !strings.Contains(response.Body.String(), "event: message_stop") ||
		strings.Contains(response.Body.String(), "physical-secret") || strings.Contains(response.Body.String(), "[DONE]") {
		t.Fatalf("Claude SSE response=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
}

func TestServiceClaudeErrorsUseSafeEnvelope(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(response, "upstream-secret-detail")
	}))
	defer upstream.Close()
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveClaudeMessage(service, apikey.Principal{ModelGrants: []string{"logical-1"}},
		`{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"never-log-this"}]}`)
	if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), `"type":"api_error"`) ||
		strings.Contains(response.Body.String(), "secret") || strings.Contains(response.Body.String(), "never-log") {
		t.Fatalf("Claude error=%d body=%s", response.Code, response.Body.String())
	}
}

func TestServiceClaudeValidationStopsBeforeCatalog(t *testing.T) {
	fake := &fakeInferenceCatalog{}
	service, err := NewService(fake, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	response := serveClaudeMessage(service, apikey.Principal{},
		`{"model":"logical/chat","messages":[{"role":"user","content":"missing max"}]}`)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"type":"invalid_request_error"`) {
		t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.dispatchCalls != 0 || fake.callback != 0 {
		t.Fatalf("invalid request reached catalog: %+v", fake)
	}
}

func TestServiceMapsClaudeQuotaToRateLimitEnvelope(t *testing.T) {
	usage := &staticQuotaUsage{requests: 1}
	service, err := NewService(&fakeInferenceCatalog{dispatch: inferenceCatalogForURL("http://127.0.0.1:8000").dispatch}, scheduler.NewBroker(), Options{
		Limiter: quotaLimiterWithUsage(usage),
	})
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(1)
	response := serveClaudeMessage(service, apikey.Principal{
		APIKeyID: "key-limited", ModelGrants: []string{"logical-1"},
		Limits: apikey.Limits{RequestsPerMinute: &limit},
	}, `{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"secret-input"}]}`)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" ||
		!strings.Contains(response.Body.String(), `"type":"rate_limit_error"`) ||
		strings.Contains(response.Body.String(), "secret-input") {
		t.Fatalf("quota response=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
}

func serveClaudeMessage(service *Service, principal apikey.Principal, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "http://tokenmanager.test/v1/messages", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.ServeMessage(response, request, principal)
	return response
}

func TestClaudeAliasDispatchAndMetering(t *testing.T) {
	const alias = "claude-compat@xulab-flash"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model  string
			Stream bool
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Model != "physical/model" {
			t.Error("upstream model mismatch")
		}
		if in.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, wire(answer, toolUsage, "[DONE]"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
	}))
	defer up.Close()
	routes := inferenceCatalogForURL(up.URL)
	routes.dispatch.Name = "DeepSeek-Flash"
	meter := &fakeMeter{}
	service, err := NewService(routes, scheduler.NewBroker(), Options{Meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	h := server.NewAnthropicHandler(fixtureAuth{}, nil, service, config.Default().Listeners.Anthropic.ModelAliases...)
	for _, name := range []string{alias, "DeepSeek-Flash"} {
		for _, stream := range []string{"true", "false"} {
			r := httptest.NewRequest("POST", "/v1/messages?beta=true", strings.NewReader(`{"model":"`+name+`","max_tokens":128,"stream":`+stream+`,"messages":[{"role":"user","content":"fixture"}]}`))
			r.Header.Set("Content-Type", "application/json")
			if stream == "true" {
				r.Header.Set("Authorization", "Bearer fixture")
				r.Header.Set("anthropic-version", "2026-10-21")
			} else {
				r.Header.Set("x-api-key", "fixture")
				r.Header.Set("anthropic-version", "2023-06-01")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"model":"`+name+`"`) || strings.Contains(w.Body.String(), "physical/model") {
				t.Fatalf("alias response %d %s", w.Code, w.Body)
			}
			routes.mu.Lock()
			if routes.model != "DeepSeek-Flash" || len(routes.grants) != 1 || routes.grants[0] != "logical-1" {
				t.Error("wrong model or ACL")
			}
			routes.mu.Unlock()
		}
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if len(meter.requests) != 4 || len(meter.finals) != 4 {
		t.Fatal("unexpected metering count")
	}
	for i, r := range meter.requests {
		usage := meter.finals[i].Usage
		if r.Protocol != metering.ProtocolClaude || r.LogicalModelID != "logical-1" || r.APIKeyID != "key-1" || usage == nil || usage.InputTokens != 7 || usage.OutputTokens != 2 {
			t.Error("alias changed accounting")
		}
	}
}

func TestClaudeDesktopMessages(t *testing.T) {
	const model = "DeepSeek-V4.1-Flash-1214"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got chatRequest
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&got); err != nil {
			t.Errorf("upstream request: %v", err)
			return
		}
		if got.Model != model || !got.Stream || len(got.Tools) != 1 || got.Tools[0].Function.Name != "lookup" || r.Header.Get("anthropic-beta") != "" || r.URL.RawQuery != "" {
			t.Error("incorrect target, function schema or negotiation")
		}
		if got.Template == nil || got.Template.Thinking == nil || !*got.Template.Thinking || got.Template.Effort == nil || *got.Template.Effort != 50 || got.ReasoningEffort != "" || got.ClientThinking != nil {
			t.Error("expected DeepSeek medium effort")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire(answer, toolUsage, "[DONE]"))
	}))
	defer up.Close()
	routes := inferenceCatalogForURL(up.URL)
	routes.dispatch.Name = "DeepSeek-Flash"
	routes.dispatch.Targets[0].Provider = catalog.ProviderVLLM
	routes.dispatch.Targets[0].UpstreamModelID = model
	svc, err := NewService(routes, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	h := server.NewAnthropicHandler(fixtureAuth{}, nil, svc, config.Default().Listeners.Anthropic.ModelAliases...)
	r := httptest.NewRequest("POST", "/v1/messages?beta=true", strings.NewReader(`{
 "model":"claude-compat@xulab-flash","stream":true,"max_tokens":32000,
 "thinking":{"type":"adaptive"},"output_config":{"effort":"medium"},
 "tools":[{"name":"lookup","input_schema":{"type":"object"},"defer_loading":true}],
 "messages":[{"role":"user","content":[{"type":"text","text":"fixture","cache_control":{"type":"ephemeral"}}]}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer fixture")
	r.Header.Set("anthropic-version", "2023-06-01")
	r.Header.Set("anthropic-beta", "claude-code-20250219,interleaved-thinking-2025-05-14,tool-search-tool-2025-10-19,effort-2025-11-24")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "message_stop") {
		t.Fatalf("desktop stream: %d %s", w.Code, w.Body)
	}
}
