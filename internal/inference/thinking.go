package inference

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type thinkingTemplate struct {
	Effort   *int  `json:"reasoning_effort,omitempty"`
	Clear    *bool `json:"clear_thinking,omitempty"`
	Thinking *bool `json:"thinking,omitempty"`
	Enable   *bool `json:"enable_thinking,omitempty"`
	Preserve *bool `json:"preserve_thinking,omitempty"`
}

// Clients may encode one selection using both provider and OpenAI conventions.
func normalizeClientThinking(r *chatRequest) bool {
	// Bound case conversion to the longest supported name.
	if len(r.ReasoningEffort) > len("minimal") || (r.ClientReasoning != nil && len(r.ClientReasoning.Effort) > len("minimal")) {
		return false
	}
	r.ReasoningEffort = strings.ToLower(r.ReasoningEffort)
	mergeEnabled := func(v bool) bool {
		if r.EnableThinking != nil && *r.EnableThinking != v {
			return false
		}
		r.EnableThinking = &v
		return true
	}
	if t := r.ClientThinking; t != nil {
		if t.Type != "enabled" && t.Type != "disabled" || !mergeEnabled(t.Type == "enabled") {
			return false
		}
	}
	if t := r.ClientReasoning; t != nil {
		if t.Enabled == nil && t.Effort == "" || t.Enabled != nil && !mergeEnabled(*t.Enabled) {
			return false
		}
		if effort := strings.ToLower(t.Effort); effort != "" {
			if r.ReasoningEffort != "" && r.ReasoningEffort != effort {
				return false
			}
			r.ReasoningEffort = effort
		}
	}
	r.ClientThinking = nil
	r.ClientReasoning = nil
	return true
}

func validThinking(r chatRequest) bool {
	// Numeric template effort is generated only after the physical model is known.
	if r.Template != nil && r.Template.Effort != nil {
		return false
	}
	if r.ThinkingTokenBudget != nil && (*r.ThinkingTokenBudget < 0 || *r.ThinkingTokenBudget > 1048576) {
		return false
	}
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
	r.continuousUsage = t.Provider == catalog.ProviderVLLM
	// Apply harness-specific defaults only to DSH requests.
	dsh := isDSH(agent)
	name := strings.ToLower(path.Base(t.UpstreamModelID))
	explicit := r.ReasoningEffort != "" || r.EnableThinking != nil || (r.Template != nil && r.Template.Enable != nil)
	if isDeepSeek41Flash(t) && (dsh || explicit || (r.Template != nil && r.Template.Thinking != nil)) {
		return rewriteDeepSeek41(r, t.UpstreamModelID)
	}
	if (dsh || explicit) && t.Provider == catalog.ProviderVLLM && isGLM53Flash(name) {
		return rewriteGLM53Chat(r, t.UpstreamModelID)
	}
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

func isGLM53Flash(name string) bool {
	name = strings.Replace(name, "glm-", "glm", 1)
	return name == "glm5.3-flash" || strings.HasPrefix(name, "glm5.3-flash-")
}

func rewriteGLM53Chat(r chatRequest, model string) ([]byte, error) {
	// The template defaults unknown efforts to Max. Off also needs a sampler budget.
	enabled := r.EnableThinking
	if r.Template != nil && r.Template.Enable != nil {
		enabled = r.Template.Enable
	}
	switch r.ReasoningEffort {
	case "":
		r.ReasoningEffort = "high" // DSH Medium maps to the native High level.
		if enabled != nil && !*enabled {
			r.ReasoningEffort = "off"
		}
	case "medium":
		r.ReasoningEffort = "high"
	case "minimal":
		r.ReasoningEffort = "low"
	case "xhigh":
		r.ReasoningEffort = "max"
	}
	if r.ReasoningEffort == "off" || r.ReasoningEffort == "none" {
		zero := 0
		r.ThinkingTokenBudget = &zero
		r.ReasoningEffort = "low"
	}
	r.EnableThinking = nil
	if r.Template != nil {
		template := *r.Template
		template.Enable = nil
		r.Template = &template
	}
	// A retry may use a different model family with another replay field.
	var copied bool
	for i, m := range r.Messages {
		if m.Role != "assistant" || m.Reasoning != nil || (m.ReasoningContent == nil && m.ReasoningText == nil) {
			continue
		}
		if !copied {
			r.Messages = slices.Clone(r.Messages)
			copied = true
		}
		m.Reasoning = m.ReasoningContent
		if m.Reasoning == nil {
			m.Reasoning = m.ReasoningText
		}
		m.ReasoningContent, m.ReasoningText = nil, nil
		r.Messages[i] = m
	}
	return rewriteChatUpstreamRequest(r, model)
}
