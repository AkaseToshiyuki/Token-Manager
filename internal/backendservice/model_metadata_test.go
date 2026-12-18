package backendservice

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
)

func TestSafeModelMetadataUsesConservativeProviderEvidence(t *testing.T) {
	t.Parallel()
	contextWindow := int64(32768)
	tests := []struct {
		name      string
		kind      provider.Kind
		chatState string
	}{
		{name: "vLLM", kind: provider.KindVLLM, chatState: "supported"},
		{name: "llama.cpp", kind: provider.KindLlamaCPP, chatState: "supported"},
		{name: "generic", kind: provider.KindGenericOpenAI, chatState: "unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			encoded := safeModelMetadata(test.kind, provider.Model{
				ID: "private-model-name", ContextWindowTokens: &contextWindow, RuntimeContextWindow: 4096,
			})
			var metadata discoveredModelMetadata
			if err := json.Unmarshal([]byte(encoded), &metadata); err != nil {
				t.Fatal(err)
			}
			if metadata.Capabilities["openai_models"].State != "supported" ||
				metadata.Capabilities["chat_completions"].State != test.chatState ||
				metadata.Capabilities["tool_calling"].State != "unknown" ||
				metadata.Capabilities["vision"].State != "unknown" {
				t.Fatalf("capabilities = %+v", metadata.Capabilities)
			}
			if metadata.ContextWindowTokens == nil || metadata.ContextWindowTokens.Value != contextWindow {
				t.Fatalf("context window = %+v", metadata.ContextWindowTokens)
			}
			wantSource := map[provider.Kind]string{provider.KindLlamaCPP: "llama_props_slot_n_ctx", provider.KindVLLM: "models_max_model_len"}[test.kind]
			if w := metadata.RuntimeContextWindow; (w == nil) != (wantSource == "") || (w != nil && (w.Value != 4096 || w.Source != wantSource || w.Confidence != "high")) {
				t.Fatalf("runtime evidence = %+v, want source %q", w, wantSource)
			}
			if strings.Contains(encoded, "private-model-name") || strings.Contains(encoded, "secret") ||
				strings.Contains(encoded, "base_url") {
				t.Fatalf("unsafe value entered metadata: %s", encoded)
			}
		})
	}
}

func TestDeepSeekVisionEvidenceIsBuildSpecific(t *testing.T) {
	no := false
	const id = "DeepSeek-V4.1-Flash-1214"
	for _, c := range []struct {
		kind     provider.Kind
		model    string
		declared *bool
		want     string
	}{
		{provider.KindVLLM, "org/" + id, nil, "supported"},
		{provider.KindVLLM, id, &no, "unsupported"},
		{provider.KindVLLM, "DeepSeek-V4.1-Flash-1017", nil, "unknown"},
		{provider.KindVLLM, id + "-other", nil, "unknown"},
		{provider.KindGenericOpenAI, id, nil, "unknown"},
	} {
		var meta discoveredModelMetadata
		raw := safeModelMetadata(c.kind, provider.Model{ID: c.model, VisionInput: c.declared})
		if json.Unmarshal([]byte(raw), &meta) != nil || meta.Capabilities["vision"].State != c.want {
			t.Fatalf("%s %s: %s", c.kind, c.model, raw)
		}
	}
}
