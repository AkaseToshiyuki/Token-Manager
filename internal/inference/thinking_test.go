package inference

import (
	"encoding/json"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"testing"
)

func TestDSHThinkingLevels(t *testing.T) {
	for _, tc := range []struct {
		agent, model, effort string
		p                    catalog.Provider
		want                 *bool
	}{
		{"deepseek-harness/0.2.1-rc.5", "Qwen3.8-Flash-Next-FP8", "", catalog.ProviderVLLM, boolRef(false)},
		{"deepseek-harness/1", "Qwen/Qwen3-8B", "low", catalog.ProviderSGLang, boolRef(true)},
		{"deepseek-harness/1", "Qwen3.5-9B", "medium", catalog.ProviderVLLM, boolRef(true)},
		{"deepseek-harness/1", "Qwen3.5-9B", "high", catalog.ProviderVLLM, boolRef(true)},
		{"ordinary", "Qwen3-32B", "", catalog.ProviderVLLM, nil},
		{"deepseek-harness/1", "another", "", catalog.ProviderVLLM, nil},
		{"deepseek-harness/1", "Qwen3-32B", "", catalog.ProviderGenericOpenAI, nil},
	} {
		data, err := rewriteThinkingChat(chatRequest{ReasoningEffort: tc.effort}, catalog.DispatchTarget{UpstreamModelID: tc.model, Provider: tc.p}, tc.agent)
		if err != nil {
			t.Fatal(err)
		}
		var out chatRequest
		if err = json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		if out.ReasoningEffort != tc.effort || tc.want == nil && out.Template != nil || tc.want != nil && (out.Template == nil || out.Template.Enable == nil || *out.Template.Enable != *tc.want) {
			t.Fatalf("%+v: %s", tc, data)
		}
	}
	if validThinking(chatRequest{ReasoningEffort: "high", EnableThinking: boolRef(false)}) {
		t.Fatal("conflict accepted")
	}
}
func boolRef(b bool) *bool { return &b }

func TestModelSpecificEffortAndLlamaBudget(t *testing.T) {
	for _, tc := range []struct {
		model                        string
		provider                     catalog.Provider
		effort, metadata, wantEffort string
		budget                       int
		enable                       bool
	}{
		{"Qwen3.8-Flash-Next-FP8", catalog.ProviderVLLM, "high", "", "xhigh", 0, true},
		{"Qwen/Qwen3-8B", catalog.ProviderLlamaCPP, "medium", "", "", 2048, true},
		{"Qwen3-8B", catalog.ProviderLlamaCPP, "high", `{"reasoning_effort_levels":["low","medium","xhigh"]}`, "xhigh", 0, true},
		{"Qwen3-8B", catalog.ProviderLlamaCPP, "", "", "", 0, false},
		{"Qwen3-30B-A3B-Thinking-2507", catalog.ProviderVLLM, "", "", "", 0, false},
		{"DeepSeek-V3.1", catalog.ProviderVLLM, "low", "", "low", 0, true},
	} {
		b, err := rewriteThinkingChat(chatRequest{ReasoningEffort: tc.effort}, catalog.DispatchTarget{Provider: tc.provider, UpstreamModelID: tc.model, MetadataJSON: tc.metadata}, "deepseek-harness/test")
		if err != nil {
			t.Fatal(err)
		}
		var v chatRequest
		if err = json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		if v.ReasoningEffort != tc.wantEffort || tc.budget != 0 && (v.ThinkingBudget == nil || *v.ThinkingBudget != tc.budget) || tc.budget == 0 && v.ThinkingBudget != nil {
			t.Fatalf("%s %s", tc.model, b)
		}
		if tc.model == "DeepSeek-V3.1" {
			if v.Template == nil || v.Template.Thinking == nil || !*v.Template.Thinking {
				t.Fatal(string(b))
			}
		} else if tc.model == "Qwen3-30B-A3B-Thinking-2507" {
			if v.Template != nil {
				t.Fatal(string(b))
			}
		} else if v.Template == nil || v.Template.Enable == nil || *v.Template.Enable != tc.enable {
			t.Fatal(string(b))
		}
	}
}
