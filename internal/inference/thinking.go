package inference

import (
	"path"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type thinkingTemplate struct {
	Enable   *bool `json:"enable_thinking,omitempty"`
	Preserve *bool `json:"preserve_thinking,omitempty"`
}

func validThinking(r chatRequest) bool {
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
	qwen := strings.HasPrefix(strings.ToLower(path.Base(t.UpstreamModelID)), "qwen3")
	templateBackend := t.Provider == catalog.ProviderVLLM || t.Provider == catalog.ProviderSGLang
	if r.ReasoningEffort == "off" {
		r.ReasoningEffort = "none"
	}
	if templateBackend && qwen && (dsh || r.ReasoningEffort != "" || r.EnableThinking != nil) {
		var template thinkingTemplate
		if r.Template != nil {
			template = *r.Template
		}
		if template.Enable == nil {
			enabled := r.ReasoningEffort != "" && r.ReasoningEffort != "none"
			if r.EnableThinking != nil {
				enabled = *r.EnableThinking
			}
			template.Enable = &enabled
		}
		r.Template = &template
		r.EnableThinking = nil
		// Older Qwen servers accept the template switch but reject the effort spelling "none".
		if r.ReasoningEffort == "none" {
			r.ReasoningEffort = ""
		}
	}
	return rewriteChatUpstreamRequest(r, t.UpstreamModelID)
}
