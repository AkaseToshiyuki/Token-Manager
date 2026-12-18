package backendservice

import (
	"encoding/json"
	"path"
	"strings"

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
	ReasoningLevels      []string                      `json:"reasoning_effort_levels,omitempty"`
	ReportedConcurrency  *contextWindowEvidence        `json:"reported_concurrency,omitempty"`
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
	// This vLLM build accepts images but omits modalities in /v1/models.
	// Never infer vision for the earlier text-only 1017 build or override a denial.
	if kind == provider.KindVLLM && model.VisionInput == nil && strings.EqualFold(path.Base(model.ID), "DeepSeek-V4.1-Flash-1214") {
		metadata.Capabilities["vision"] = capabilityEvidence{State: "supported", Source: "provider_contract", Confidence: "medium"}
	}
	for modality, supported := range map[string]*bool{"vision": model.VisionInput, "video": model.VideoInput} {
		if supported == nil {
			continue
		}
		state := "unsupported"
		if *supported {
			state = "supported"
		}
		metadata.Capabilities[modality] = capabilityEvidence{State: state, Source: "models_endpoint", Confidence: "high"}
	}
	if kind == provider.KindLlamaCPP {
		metadata.ReasoningLevels = model.ReasoningLevels
	}
	if model.ContextWindowTokens != nil {
		metadata.ContextWindowTokens = &contextWindowEvidence{
			Value: *model.ContextWindowTokens, Source: "models_endpoint", Confidence: "high",
		}
	}
	if n := model.ReportedConcurrency; n > 0 && n <= 1024 {
		source := map[provider.Kind]string{
			provider.KindVLLM:     "vllm_kv_cache_max_concurrency",
			provider.KindSGLang:   "sglang_max_running_requests",
			provider.KindLlamaCPP: "llama_total_slots",
			provider.KindLMStudio: "lmstudio_loaded_parallel",
		}[kind]
		if source != "" {
			metadata.ReportedConcurrency = &contextWindowEvidence{Value: int64(n), Source: source, Confidence: "high"}
		}
	}
	if n := model.RuntimeContextWindow; n > 0 && n <= (1<<31)-1 {
		switch kind {
		case provider.KindOllama:
			metadata.RuntimeContextWindow = &contextWindowEvidence{Value: n, Source: "ollama_loaded_context", Confidence: "high"}
		case provider.KindLMStudio:
			metadata.RuntimeContextWindow = &contextWindowEvidence{Value: n, Source: "lmstudio_loaded_context", Confidence: "high"}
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
