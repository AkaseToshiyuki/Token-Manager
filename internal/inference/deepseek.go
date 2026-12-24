package inference

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

func isDSH(agent string) bool { return strings.HasPrefix(strings.ToLower(agent), "deepseek-harness/") }

func isDeepSeek41Flash(t catalog.DispatchTarget) bool {
	name := strings.ToLower(path.Base(t.UpstreamModelID))
	const family = "deepseek-v4.1-flash"
	return t.Provider == catalog.ProviderVLLM && (name == family || strings.HasPrefix(name, family+"-"))
}

func rewriteDeepSeek41(r chatRequest, model string) ([]byte, error) {
	var template thinkingTemplate
	if r.Template != nil {
		template = *r.Template
	}
	enabled := r.ReasoningEffort != "off" && r.ReasoningEffort != "none"
	for _, flag := range []*bool{r.EnableThinking, template.Enable, template.Thinking} {
		if flag != nil && !*flag {
			enabled = false
		}
	}
	r.EnableThinking = nil
	template.Enable = nil
	template.Thinking = &enabled
	if !enabled {
		r.ReasoningEffort = "none"
		template.Effort = nil
	} else {
		// Native low renders as 50 and xhigh as 75. Use the numeric template
		// field alone so vLLM cannot override it with a coarser named level.
		var effort int
		switch r.ReasoningEffort {
		case "minimal":
			effort = 1
		case "low":
			effort = 25
		case "", "medium":
			effort = 50
		case "high":
			effort = 75
		case "xhigh":
			effort = 90
		case "max":
			effort = 100
		default:
			return nil, errInvalidChatRequest
		}
		template.Effort = &effort
		r.ReasoningEffort = ""
	}
	r.Template = &template
	return rewriteChatUpstreamRequest(r, model)
}

func deepSeekHistoryPool(model catalog.DispatchModel) bool {
	if len(model.Targets) == 0 || len(model.Rules) != 0 {
		return false
	}
	for _, t := range model.Targets {
		if !isDeepSeek41Flash(t) {
			return false
		}
	}
	return true
}

// Only a later textual user turn can make an image historical. In particular,
// a tool result with a fresh attachment must never be presented as seen.
func projectDeepSeekHistory(r *chatRequest) (tokenEstimate, bool) {
	if r.media.videos != 0 || r.media.imageCount == 0 {
		return tokenEstimate{}, false
	}
	last := len(r.Messages) - 1
	for last >= 0 && r.Messages[last].Role != "user" {
		last--
	}
	if last < 1 {
		return tokenEstimate{}, false
	}
	next := *r
	next.Messages = slices.Clone(r.Messages)
	hasText := false
	for i := range next.Messages {
		m := &next.Messages[i]
		if m.Role != "user" {
			continue
		}
		if len(m.Content) == 0 || m.Content[0] != '[' {
			if i == last {
				var text string
				if json.Unmarshal(m.Content, &text) == nil {
					hasText = strings.TrimSpace(text) != ""
				}
			}
			continue
		}
		var parts []userPart
		if json.Unmarshal(m.Content, &parts) != nil {
			return tokenEstimate{}, false
		}
		changed := false
		for j, p := range parts {
			if i == last && p.Text != nil && strings.TrimSpace(*p.Text) != "" {
				hasText = true
			}
			if p.Image == nil {
				continue
			}
			if i == last {
				return tokenEstimate{}, false
			}
			marker := "[Earlier image unavailable on this text-only model]"
			parts[j] = userPart{Type: "text", Text: &marker}
			changed = true
		}
		if changed {
			raw, err := marshalUpstreamJSON(parts)
			if err != nil {
				return tokenEstimate{}, false
			}
			m.Content = raw
		}
	}
	if !hasText {
		return tokenEstimate{}, false
	}
	next.media = chatMedia{}
	raw, err := marshalUpstreamJSON(next)
	defer clear(raw)
	if err != nil {
		return tokenEstimate{}, false
	}
	*r = next
	return estimatedChatTokens(next, len(raw)), true
}
