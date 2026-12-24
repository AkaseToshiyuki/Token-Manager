package inference

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

const deepSeekAgent = "deepseek-harness/0.2.1-rc.5"

func TestDeepSeek41Effort(t *testing.T) {
	target := catalog.DispatchTarget{UpstreamModelID: "local/DeepSeek-V4.1-Flash-1017", Provider: catalog.ProviderVLLM}
	for _, tc := range []struct {
		in, out string
		want    int
	}{
		{"", "", 50}, {"medium", "", 50}, {"off", "none", 0}, {"none", "none", 0},
		{"minimal", "", 1}, {"low", "", 25}, {"high", "", 75}, {"xhigh", "", 90}, {"max", "", 100},
	} {
		max := 32768
		r := chatRequest{ReasoningEffort: tc.in, MaxCompletionTokens: &max, Stream: true}
		raw, err := rewriteThinkingChat(r, target, deepSeekAgent)
		var out chatRequest
		if err != nil || json.Unmarshal(raw, &out) != nil || out.Template == nil || out.Template.Thinking == nil || *out.Template.Thinking != (tc.want > 0) || out.ReasoningEffort != tc.out || out.Model != target.UpstreamModelID || out.MaxCompletionTokens == nil || *out.MaxCompletionTokens != max || out.StreamOptions == nil || !out.StreamOptions.IncludeUsage {
			t.Errorf("effort %s mapping failed", tc.in)
			continue
		}
		if (out.Template.Effort != nil) != (tc.want > 0) || tc.want > 0 && *out.Template.Effort != tc.want {
			t.Errorf("effort %s numeric mapping failed", tc.in)
		}
	}
	for _, r := range []chatRequest{{EnableThinking: boolRef(false)}, {Template: &thinkingTemplate{Enable: boolRef(false)}}, {Template: &thinkingTemplate{Thinking: boolRef(false)}}} {
		raw, e := rewriteThinkingChat(r, target, deepSeekAgent)
		if e != nil || !strings.Contains(string(raw), `"reasoning_effort":"none"`) {
			t.Fatal("off switch ignored")
		}
	}
	raw, _ := rewriteThinkingChat(chatRequest{}, target, "other")
	if strings.Contains(string(raw), "thinking") {
		t.Fatal("changed non-DSH default")
	}
	target.Provider = catalog.ProviderGenericOpenAI
	if isDeepSeek41Flash(target) {
		t.Fatal("misclassified provider")
	}
}

func TestDeepSeek41ClientLevels(t *testing.T) {
	target := catalog.DispatchTarget{Provider: catalog.ProviderVLLM, UpstreamModelID: "local/DeepSeek-V4.1-Flash-1214"}
	for level, want := range map[string]int{"Minimal": 1, "Low": 25, "Medium": 50, "High": 75, "XHigh": 90, "Max": 100} {
		t.Run(level, func(t *testing.T) {
			const base = `"model":"m","stream":true,"messages":[{"role":"user","content":"x"}]`
			post := func(url, body string) *http.Request {
				req := httptest.NewRequest("POST", url, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				return req
			}
			chat, _, _, err := readChatRequest(post("/v1/chat/completions", fmt.Sprintf(`{%s,"reasoning_effort":%q,"reasoning":{"effort":%q},"chat_template_kwargs":{"clear_thinking":false}}`, base, level, strings.ToLower(level))))
			if err != nil {
				t.Fatal(err)
			}
			responses, _, err := translateResponses([]byte(fmt.Sprintf(`{"model":"m","stream":true,"input":"x","reasoning":{"effort":%q}}`, level)))
			if err != nil {
				t.Fatal(err)
			}
			messages, _, _, err := readClaudeRequest(post("/v1/messages", fmt.Sprintf(`{%s,"max_tokens":64,"thinking":{"type":"adaptive"},"output_config":{"effort":%q}}`, base, level)))
			if err != nil {
				t.Fatal(err)
			}
			for protocol, r := range map[string]chatRequest{"chat": chat, "responses": responses, "messages": messages.translated} {
				raw, err := rewriteThinkingChat(r, target, "CoAnyModel")
				var out chatRequest
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &out); err != nil {
					t.Fatal(err)
				}
				if out.Template == nil || out.Template.Effort == nil || *out.Template.Effort != want ||
					out.Template.Thinking == nil || !*out.Template.Thinking {
					t.Errorf("%s: expected template effort %d with thinking on", protocol, want)
				}
				if out.ReasoningEffort != "" || out.ClientReasoning != nil || out.EnableThinking != nil || out.ClientThinking != nil {
					t.Errorf("%s: forwarded conflicting top-level fields", protocol)
				}
			}
			if chat.Template == nil || chat.Template.Effort != nil || chat.Template.Thinking != nil || chat.Template.Clear == nil || *chat.Template.Clear {
				t.Fatal("modified original template before retry")
			}
		})
	}
}

func TestDeepSeek41RetryWithGLM(t *testing.T) {
	r := chatRequest{ReasoningEffort: "xhigh", Template: &thinkingTemplate{Preserve: boolRef(true)}}
	for _, tc := range []struct{ model, want string }{
		{"DeepSeek-V4.1-Flash-1214", ""}, {"GLM-5.3-Flash", "max"}, {"other", "xhigh"},
	} {
		raw, err := rewriteThinkingChat(r, catalog.DispatchTarget{Provider: catalog.ProviderVLLM, UpstreamModelID: tc.model}, "CoAnyModel")
		var out chatRequest
		if err != nil || json.Unmarshal(raw, &out) != nil || out.ReasoningEffort != tc.want ||
			out.Template == nil || out.Template.Preserve == nil || !*out.Template.Preserve ||
			(out.Template.Effort != nil) != (tc.want == "") {
			t.Errorf("incorrect retry mapping for %s", tc.model)
		}
	}
}

func TestDeepSeek41DSHImageHistory(t *testing.T) {
	image := imageBlock(visionPNG(t, 192))
	old := imageHistory(image)
	current := strings.Replace(old, `,{"role":"user","content":"continue"}`, "", 1)
	for _, tc := range []struct {
		name, body, agent string
		vision            bool
		status            int
	}{
		{"history", old, deepSeekAgent, false, 200},
		{"array", strings.Replace(old, `"continue"`, `[{"type":"text","text":"continue"}]`, 1), deepSeekAgent, false, 200},
		{"current", current, deepSeekAgent, false, 400},
		{"other", old, "other", false, 400},
		{"vision", old, deepSeekAgent, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var c chatRequest
				if json.NewDecoder(r.Body).Decode(&c) != nil || len(c.Messages) != 4 || c.Messages[1].ToolCallID != "c" || c.Messages[0].ToolCalls[0].ID != "c" || !strings.Contains(string(c.Messages[3].Content), "continue") {
					t.Error("lost tool history")
					return
				}
				part := string(c.Messages[2].Content)
				if strings.Contains(part, "image_url") != tc.vision || !tc.vision && (!strings.Contains(part, "unavailable") || strings.Contains(part, "base64")) {
					t.Error("incorrect image projection")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":18,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
			}))
			defer up.Close()
			cat := inferenceCatalogForURL(up.URL)
			target := &cat.dispatch.Targets[0]
			target.Provider = catalog.ProviderVLLM
			target.UpstreamModelID = "DeepSeek-V4.1-Flash-1017"
			if tc.vision {
				target.MetadataJSON = `{"capabilities":{"vision":{"state":"supported"}}}`
			}
			meter := &fakeMeter{}
			svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", tc.agent)
			w := httptest.NewRecorder()
			svc.ServeChat(w, req, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
			if w.Code != tc.status {
				t.Fatalf("status %d", w.Code)
			}
			if w.Code == 400 {
				if cat.callback != 0 || !strings.Contains(w.Body.String(), "vision_unavailable") {
					t.Error("vision gate bypassed")
				}
				return
			}
			if !strings.Contains(w.Body.String(), "[DONE]") || len(meter.requests) != 1 || len(meter.finals) != 1 || meter.finals[0].Usage == nil || meter.finals[0].Usage.OutputTokens != 1 || !tc.vision && meter.requests[0].QuotaReservedTokens > 180 {
				t.Fatal("incorrect stream or media reservation")
			}
		})
	}
}
