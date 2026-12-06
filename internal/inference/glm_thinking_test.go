package inference

import (
	"encoding/json"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

func TestGLM53DSHEffort(t *testing.T) {
	for effort, want := range map[string]string{"": "high", "off": "low", "none": "low", "minimal": "low", "low": "low", "medium": "high", "high": "high", "xhigh": "max", "max": "max"} {
		out, err := rewriteThinkingChat(chatRequest{ReasoningEffort: effort}, catalog.DispatchTarget{Provider: catalog.ProviderVLLM, UpstreamModelID: "zai-org/GLM-5.3-Flash-FP8"}, "deepseek-harness/1")
		if err != nil {
			t.Fatal(err)
		}
		var body chatRequest
		off := effort == "off" || effort == "none"
		if json.Unmarshal(out, &body) != nil || body.ReasoningEffort != want || off != (body.ThinkingTokenBudget != nil) || off && *body.ThinkingTokenBudget != 0 {
			t.Fatalf("effort %q: %s", effort, out)
		}
	}
	for _, tc := range []struct {
		provider     catalog.Provider
		model, agent string
	}{
		{catalog.ProviderVLLM, "GLM5.3-Flash", "ordinary"},
		{catalog.ProviderGenericOpenAI, "GLM-5.3-Flash", "deepseek-harness/1"},
		{catalog.ProviderVLLM, "GLM-5.3", "deepseek-harness/1"},
		{catalog.ProviderVLLM, "GLM-5.3-Flashlight", "deepseek-harness/1"},
	} {
		out, err := rewriteThinkingChat(chatRequest{}, catalog.DispatchTarget{Provider: tc.provider, UpstreamModelID: tc.model}, tc.agent)
		if err != nil {
			t.Fatal(err)
		}
		var body chatRequest
		if json.Unmarshal(out, &body) != nil || body.ReasoningEffort != "" || body.Template != nil {
			t.Fatalf("%+v: %s", tc, out)
		}
	}
}

func TestGLM53ReplayIsTargetLocal(t *testing.T) {
	var r chatRequest
	err := json.Unmarshal([]byte(`{"model":"route","stream":true,"chat_template_kwargs":{"enable_thinking":false,"clear_thinking":false},"messages":[{"role":"assistant","reasoning_content":"history","content":null,"tool_calls":[{"id":"t","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"t","content":"result"},{"role":"assistant","reasoning_text":"second"},{"role":"assistant","reasoning":"native","reasoning_content":"alias"}]}`), &r)
	if err != nil {
		t.Fatal(err)
	}
	out, err := rewriteThinkingChat(r, catalog.DispatchTarget{Provider: catalog.ProviderVLLM, UpstreamModelID: "GLM5.3-Flash"}, "deepseek-harness/test")
	if err != nil {
		t.Fatal(err)
	}
	var v chatRequest
	if err = json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if v.ReasoningEffort != "low" || v.Template.Enable != nil || v.Template.Clear == nil || *v.Template.Clear || !v.StreamOptions.IncludeUsage || *v.Messages[0].Reasoning != "history" || *v.Messages[2].Reasoning != "second" || *v.Messages[3].Reasoning != "native" || v.Messages[1].ToolCallID != "t" || v.Messages[0].ToolCalls[0].ID != "t" {
		t.Fatalf("wrong replay %s", out)
	}
	if r.Messages[0].Reasoning != nil || r.Messages[0].ReasoningContent == nil || r.Template.Enable == nil {
		t.Fatal("modified original request")
	}
}

func TestGLMExplicitThinkingControls(t *testing.T) {
	budget := 72
	for _, tc := range []struct {
		in     chatRequest
		effort string
		budget *int
	}{
		{chatRequest{EnableThinking: boolRef(true)}, "high", nil},
		{chatRequest{ThinkingTokenBudget: &budget}, "high", &budget},
		{chatRequest{ReasoningEffort: "high", ThinkingTokenBudget: &budget}, "high", &budget},
	} {
		out, err := rewriteThinkingChat(tc.in, catalog.DispatchTarget{Provider: catalog.ProviderVLLM, UpstreamModelID: "glm5.3-flash"}, "deepseek-harness/1")
		if err != nil {
			t.Fatal(err)
		}
		var body chatRequest
		if err = json.Unmarshal(out, &body); err != nil {
			t.Fatal(err)
		}
		if body.ReasoningEffort != tc.effort || (body.ThinkingTokenBudget == nil) != (tc.budget == nil) || tc.budget != nil && *body.ThinkingTokenBudget != *tc.budget {
			t.Fatalf("unexpected request %s", out)
		}
	}
	budget = -1
	if validThinking(chatRequest{ThinkingTokenBudget: &budget}) {
		t.Fatal("accepted negative vLLM thinking token budget")
	}
}

func TestGLM53ExplicitClientEffort(t *testing.T) {
	for effort, want := range map[string]string{"": "", "off": "low", "medium": "high"} {
		raw, err := rewriteThinkingChat(chatRequest{ReasoningEffort: effort}, catalog.DispatchTarget{Provider: catalog.ProviderVLLM, UpstreamModelID: "GLM-5.3-Flash"}, "ai-sdk/openai-compatible")
		var body chatRequest
		if err != nil || json.Unmarshal(raw, &body) != nil || body.ReasoningEffort != want || (effort == "off") != (body.ThinkingTokenBudget != nil) {
			t.Fatalf("mapping for %q", effort)
		}
	}
}

func TestZCodeChatThinkingAliases(t *testing.T) {
	for _, tc := range []struct {
		fields string
		valid  bool
	}{
		{`"thinking":{"type":"enabled"},"enable_thinking":true,"reasoning_effort":"high","reasoning":{"effort":"high"}`, true},
		{`"thinking":{"type":"disabled"},"enable_thinking":false,"reasoning_effort":"none","reasoning":{"effort":"none"}`, true},
		{`"thinking":{"type":"enabled"},"reasoning":{"enabled":false}`, false},
		{`"reasoning_effort":"high","reasoning":{"effort":"medium"}`, false},
		{`"thinking":{"type":"other"}`, false},
	} {
		var req chatRequest
		if err := json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":"fixture"}],`+tc.fields+`}`), &req); err != nil {
			t.Fatal(err)
		}
		if valid := validateChatRequest(&req) == nil; valid != tc.valid {
			t.Fatalf("aliases %s valid=%v", tc.fields, valid)
		}
		if tc.valid && (req.ClientReasoning != nil || req.ClientThinking != nil) {
			t.Fatal("client aliases forwarded")
		}
	}
}
