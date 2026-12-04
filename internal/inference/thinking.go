package inference

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type thinkingTemplate struct {
	Thinking *bool `json:"thinking,omitempty"`
	Enable   *bool `json:"enable_thinking,omitempty"`
	Preserve *bool `json:"preserve_thinking,omitempty"`
}

func validThinking(r chatRequest) bool {
	if r.ThinkingBudget != nil && (*r.ThinkingBudget < -1 || *r.ThinkingBudget > 1048576) {
		return false
	}
	switch r.ReasoningEffort {
	case "", "off", "none", "minimal", "low", "medium", "high", "xhigh", "max":
	default:
		return false
	}
	enabled := r.EnableThinking
	if r.Template != nil && r.Template.Enable != nil {
		if enabled != nil && *enabled != *r.Template.Enable {
			return false
		}
		enabled = r.Template.Enable
	}
	return enabled == nil || r.ReasoningEffort == "" || *enabled == (r.ReasoningEffort != "none" && r.ReasoningEffort != "off")
}

func rewriteThinkingChat(r chatRequest, t catalog.DispatchTarget, agent string) ([]byte, error) {
	// Only DSH's configurable OpenAI adapter uses an omitted effort to mean Off.
	dsh := strings.HasPrefix(strings.ToLower(agent), "deepseek-harness/")
	name := strings.ToLower(path.Base(t.UpstreamModelID))
	qwen := strings.HasPrefix(name, "qwen3") && !strings.Contains(name, "thinking") && !strings.Contains(name, "instruct-2507") && !strings.Contains(name, "coder") && !strings.Contains(name, "embedding") && !strings.Contains(name, "reranker")
	deepseek := t.Provider == catalog.ProviderVLLM && strings.HasPrefix(name, "deepseek-v3.1")
	templateBackend := t.Provider == catalog.ProviderVLLM || t.Provider == catalog.ProviderSGLang || t.Provider == catalog.ProviderLlamaCPP
	if r.ReasoningEffort == "off" {
		r.ReasoningEffort = "none"
	}
	if !templateBackend || (!qwen && !deepseek) || (!dsh && r.ReasoningEffort == "" && r.EnableThinking == nil) {
		return rewriteChatUpstreamRequest(r, t.UpstreamModelID)
	}
	var template thinkingTemplate
	if r.Template != nil {
		template = *r.Template
	}
	enabled := r.ReasoningEffort != "" && r.ReasoningEffort != "none"
	if r.EnableThinking != nil {
		enabled = *r.EnableThinking
	}
	if template.Enable != nil {
		enabled = *template.Enable
	}
	if deepseek {
		if template.Thinking == nil {
			template.Thinking = &enabled
		}
		template.Enable = nil
	} else {
		template.Enable = &enabled
	}
	r.EnableThinking = nil
	r.Template = &template
	if strings.HasPrefix(name, "qwen3.8-flash-next") && r.ReasoningEffort == "high" {
		r.ReasoningEffort = "xhigh"
	}
	if t.Provider == catalog.ProviderLlamaCPP && dsh && enabled && r.ThinkingBudget == nil {
		var metadata struct {
			Levels []string `json:"reasoning_effort_levels"`
		}
		_ = json.Unmarshal([]byte(t.MetadataJSON), &metadata)
		if r.ReasoningEffort == "high" && !slices.Contains(metadata.Levels, "high") && slices.Contains(metadata.Levels, "xhigh") {
			r.ReasoningEffort = "xhigh"
		}
		if !slices.Contains(metadata.Levels, r.ReasoningEffort) {
			budget, ok := map[string]int{"low": 512, "medium": 2048, "high": 8192, "xhigh": 8192, "max": -1}[r.ReasoningEffort]
			if ok {
				r.ThinkingBudget = &budget
				r.ReasoningEffort = ""
			}
		}
	}
	if r.ReasoningEffort == "none" {
		r.ReasoningEffort = ""
	}
	return rewriteChatUpstreamRequest(r, t.UpstreamModelID)
}
