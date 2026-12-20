package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

const toolHead = `{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"fixture","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"double","arguments":"{\"n\":"}}]}}]}`
const toolTail = `{"id":"stream","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"3}"}}]},"finish_reason":"tool_calls"}]}`
const toolUsage = `{"id":"stream","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2}}`
const answer = `{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","content":"six"},"finish_reason":"stop"}]}`

func wire(events ...string) string { return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n" }

type fixtureAuth struct{}

func (fixtureAuth) Authenticate(_ context.Context, key []byte) (apikey.Principal, error) {
	if string(key) != "fixture" {
		return apikey.Principal{}, apikey.ErrInvalidAPIKey
	}
	return apikey.Principal{APIKeyID: "key-1", Revision: 1, Scopes: []apikey.Scope{apikey.ScopeOpenAI, apikey.ScopeClaude}, ModelGrants: []string{"logical-1"}}, nil
}

type harnessModels struct{}

func (harnessModels) ListRoutableLogicalModels(_ context.Context, grants []string) ([]catalog.RoutableLogicalModel, error) {
	if len(grants) != 1 || grants[0] != "logical-1" {
		return nil, nil
	}
	return []catalog.RoutableLogicalModel{{Name: "logical/chat", ContextLength: 4096}}, nil
}

func harnessFixture(t *testing.T) string {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model  string
			Stream bool
			Tools  []struct {
				Type     string
				Function struct {
					Name       string
					Parameters struct{ Type string }
				}
			}
			Messages []struct {
				Role    string
				Content json.RawMessage
				ID      string `json:"tool_call_id"`
				Calls   []struct {
					ID       string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "physical/model" || len(req.Tools) != 1 || req.Tools[0].Function.Parameters.Type != "object" || req.Tools[0].Function.Name != "double" || !req.Stream || len(req.Messages) == 0 {
			t.Error("unexpected upstream shape")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "tool" {
			_, _ = io.WriteString(w, wire(toolHead, toolTail, toolUsage, `{"id":"stream","choices":[],"usage":{"completion_tokens":9}}`, "[DONE]"))
			return
		}
		if len(req.Messages) < 2 {
			t.Error("missing assistant history")
			return
		}
		calls := req.Messages[len(req.Messages)-2].Calls
		if last.ID != "call_1" || !strings.Contains(string(last.Content), `"6"`) || len(calls) != 1 || calls[0].ID != last.ID || calls[0].Function.Name != "double" || calls[0].Function.Arguments != `{"n":3}` {
			t.Error("tool result lost its call or arguments")
			w.WriteHeader(400)
			return
		}
		_, _ = io.WriteString(w, wire(answer, toolUsage, "[DONE]"))
	}))
	t.Cleanup(up.Close)
	service, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/chat/completions", server.NewOpenAIHandler(fixtureAuth{}, nil, service))
	mux.Handle("/", server.NewAnthropicHandler(fixtureAuth{}, harnessModels{}, service, config.AnthropicModelAlias{ID: "claude-compat@fixture", Model: "logical/chat"}))
	gw := httptest.NewServer(mux)
	t.Cleanup(gw.Close)
	return gw.URL
}
func TestInstalledHarnessSDKs(t *testing.T) {
	root := os.Getenv("TOKENMANAGER_DSH_MODULES")
	if root == "" {
		t.Skip("set TOKENMANAGER_DSH_MODULES to DSH's node_modules")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/harness_sdk_smoke.mjs", root, harnessFixture(t))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("SDK test: %v: %s", err, out)
	}
}

func TestHarnessTwoTurnWire(t *testing.T) {
	base := harnessFixture(t)
	chat := `{"model":"logical/chat","stream":true,"store":false,"tools":[{"type":"function","function":{"name":"double","parameters":{"type":"object"}}}],"messages":[{"role":"user","content":[{"type":"text","text":"fixture"}]}%s]}`
	claude := `{"model":"logical/chat","max_tokens":256,"stream":true,"tools":[{"name":"double","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"fixture"}%s]}`
	for _, test := range []struct{ path, body, history, first, last string }{
		{"/v1/chat/completions", chat, `,{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"double","arguments":"{\"n\":3}"}}]},{"role":"tool","tool_call_id":"call_1","content":"6"}`, `"finish_reason":"tool_calls"`, "[DONE]"},
		{"/v1/messages", claude, `,{"role":"assistant","content":[{"type":"tool_use","name":"double","id":"call_1","input":{"n":3}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"6"}]}`, "input_json_delta", "message_stop"},
	} {
		for i, extra := range []string{"", test.history} {
			req, _ := http.NewRequest("POST", base+test.path, strings.NewReader(fmt.Sprintf(test.body, extra)))
			req.Header.Set("Content-Type", "application/json")
			if test.path == "/v1/messages" {
				req.Header.Set("x-api-key", "fixture")
				req.Header.Set("anthropic-version", "2023-06-01")
			} else {
				req.Header.Set("Authorization", "Bearer fixture")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 || !strings.Contains(string(raw), test.last) || i == 0 && (!strings.Contains(string(raw), test.first) || !strings.Contains(string(raw), "call_1")) || i == 1 && !strings.Contains(string(raw), "six") {
				t.Fatalf("invalid turn %s %d: %d %s", test.path, i, resp.StatusCode, raw)
			}
		}
	}
}

func TestInstalledDSHInterleavedToolResults(t *testing.T) {
	modules := os.Getenv("TOKENMANAGER_DSH_MODULES")
	if modules == "" {
		t.Skip("set TOKENMANAGER_DSH_MODULES")
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if len(req.Messages) == 1 {
			io.WriteString(w, wire(
				`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"double","arguments":"{\"n\":1"}},{"index":1,"id":"call_b","type":"function","function":{"name":"double","arguments":"{\"n\":3"}}]}}]}`,
				`{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"4}"}},{"index":0,"function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}`,
				`{"id":"x","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":2},"completion_tokens_details":{"reasoning_tokens":1}}}`,
				`{"id":"x","choices":[],"usage":{"completion_tokens":25}}`, "[DONE]"))
			return
		}
		results := map[string]string{}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				results[m.ToolCallID] = string(m.Content)
			}
		}
		if len(results) != 2 || !strings.Contains(results["call_a"], "24") || !strings.Contains(results["call_b"], "68") {
			t.Error("misassociated tool results")
			w.WriteHeader(400)
			return
		}
		io.WriteString(w, wire(answer, toolUsage, "[DONE]"))
	}))
	defer up.Close()
	svc, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, nil, svc))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "node", "../../scripts/harness_sdk_smoke.mjs", modules, gw.URL, "parallel").CombinedOutput(); err != nil {
		t.Fatalf("parallel DSH: %s %v", out, err)
	}
}
