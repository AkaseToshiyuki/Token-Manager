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
