package backendservice

import (
	"encoding/json"

	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
)

type capabilityEvidence struct {
	State      string `json:"state"`
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
}

type contextWindowEvidence struct {
	Value      int64  `json:"value"`
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
}

type discoveredModelMetadata struct {
	Capabilities         map[string]capabilityEvidence `json:"capabilities"`
	ContextWindowTokens  *contextWindowEvidence        `json:"context_window_tokens,omitempty"`
	RuntimeContextWindow *contextWindowEvidence        `json:"runtime_context_window,omitempty"`
}

func safeModelMetadata(kind provider.Kind, model provider.Model) string {
	knownProvider := kind == provider.KindLlamaCPP || kind == provider.KindVLLM || kind == provider.KindSGLang
	chat := capabilityEvidence{State: "unknown", Source: "not_observed", Confidence: "low"}
	streaming := chat
	if knownProvider {
		chat = capabilityEvidence{State: "supported", Source: "provider_contract", Confidence: "medium"}
		streaming = chat
	}
	metadata := discoveredModelMetadata{Capabilities: map[string]capabilityEvidence{
		"openai_models":    {State: "supported", Source: "models_endpoint", Confidence: "high"},
		"chat_completions": chat,
		"streaming":        streaming,
		"tool_calling":     {State: "unknown", Source: "not_observed", Confidence: "low"},
		"vision":           {State: "unknown", Source: "not_observed", Confidence: "low"},
	}}
	if model.ContextWindowTokens != nil {
		metadata.ContextWindowTokens = &contextWindowEvidence{
			Value: *model.ContextWindowTokens, Source: "models_endpoint", Confidence: "high",
		}
	}
	if n := model.RuntimeContextWindow; n > 0 && n <= (1<<31)-1 {
		switch kind {
		case provider.KindLlamaCPP:
			metadata.RuntimeContextWindow = &contextWindowEvidence{Value: n, Source: "llama_props_slot_n_ctx", Confidence: "high"}
		case provider.KindVLLM, provider.KindSGLang:
			metadata.RuntimeContextWindow = &contextWindowEvidence{Value: n, Source: "models_max_model_len", Confidence: "high"}
		}
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}
