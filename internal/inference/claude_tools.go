package inference

import (
	"encoding/json"
	"strings"
)

type cacheHint struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

func (c *cacheHint) valid() bool {
	return c == nil || c.Type == "ephemeral" && (c.TTL == "" || c.TTL == "5m" || c.TTL == "1h")
}

type claudeTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
	Strict      *bool           `json:"strict,omitempty"`
	Cache       *cacheHint      `json:"cache_control,omitempty"`
}
type claudeToolChoice struct {
	Type            string `json:"type"`
	Name            string `json:"name,omitempty"`
	DisableParallel *bool  `json:"disable_parallel_tool_use,omitempty"`
}
type claudeText struct {
	Type  string     `json:"type"`
	Text  *string    `json:"text"`
	Cache *cacheHint `json:"cache_control,omitempty"`
}
type claudeUse struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
	Cache *cacheHint      `json:"cache_control,omitempty"`
}
type claudeResult struct {
	Type    string          `json:"type"`
	ID      string          `json:"tool_use_id"`
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"is_error,omitempty"`
	Cache   *cacheHint      `json:"cache_control,omitempty"`
}

func jsonString(s string) json.RawMessage { raw, _ := json.Marshal(s); return raw }
func claudeTextValue(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) > 0 && raw[0] == '"' {
		err := json.Unmarshal(raw, &s)
		return s, err == nil
	}
	var a []claudeText
	if !strictValue(raw, &a) || len(a) == 0 {
		return "", false
	}
	var out strings.Builder
	for _, b := range a {
		if b.Type != "text" || b.Text == nil || !b.Cache.valid() {
			return "", false
		}
		out.WriteString(*b.Text)
	}
	return out.String(), true
}
func translateClaudeTools(request claudeRequest, out *chatRequest) error {
	if len(request.Tools) > maxToolCalls {
		return errInvalidChatRequest
	}
	for _, t := range request.Tools {
		if !object(t.InputSchema) || !t.Cache.valid() {
			return errInvalidChatRequest
		}
		out.Tools = append(out.Tools, chatTool{"function", functionDefinition{t.Name, t.Description, t.InputSchema, t.Strict}})
	}
	if c := request.ToolChoice; c != nil {
		if c.DisableParallel != nil {
			parallel := !*c.DisableParallel
			out.ParallelToolCalls = &parallel
		}
		if c.Type != "tool" && c.Name != "" {
			return errInvalidChatRequest
		}
		switch c.Type {
		case "auto", "none":
			out.ToolChoice = jsonString(c.Type)
		case "any":
			out.ToolChoice = jsonString("required")
		case "tool":
			var choice namedToolChoice
			choice.Type = "function"
			choice.Function.Name = c.Name
			out.ToolChoice, _ = json.Marshal(choice)
		default:
			return errInvalidChatRequest
		}
	}
	if len(request.System) > 0 {
		s, ok := claudeTextValue(request.System)
		if !ok {
			return errInvalidChatRequest
		}
		out.Messages = append(out.Messages, chatMessage{Role: "system", Content: jsonString(s)})
	}
	for _, m := range request.Messages {
		if len(m.Content) == 0 {
			return errInvalidChatRequest
		}
		if m.Content[0] == '"' {
			out.Messages = append(out.Messages, chatMessage{Role: m.Role, Content: m.Content})
			continue
		}
		var blocks []json.RawMessage
		if json.Unmarshal(m.Content, &blocks) != nil || len(blocks) == 0 {
			return errInvalidChatRequest
		}
		sm := chatMessage{Role: m.Role}
		var texts strings.Builder
		hasText := false
		for _, block := range blocks {
			var tag struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(block, &tag) != nil {
				return errInvalidChatRequest
			}
			switch tag.Type {
			case "text":
				var b claudeText
				if !strictValue(block, &b) || b.Text == nil || !b.Cache.valid() || len(sm.ToolCalls) > 0 {
					return errInvalidChatRequest
				}
				texts.WriteString(*b.Text)
				hasText = true
			case "tool_use":
				var b claudeUse
				if m.Role != "assistant" || !strictValue(block, &b) || !object(b.Input) || !b.Cache.valid() {
					return errInvalidChatRequest
				}
				sm.ToolCalls = append(sm.ToolCalls, chatToolCall{b.ID, "function", functionCall{b.Name, string(b.Input)}})
			case "tool_result":
				var b claudeResult
				if m.Role != "user" || hasText || !strictValue(block, &b) || !b.Cache.valid() {
					return errInvalidChatRequest
				}
				s := ""
				if len(b.Content) > 0 {
					var ok bool
					s, ok = claudeTextValue(b.Content)
					if !ok {
						return errInvalidChatRequest
					}
				}
				if b.IsError {
					s = "Tool error: " + s
				}
				out.Messages = append(out.Messages, chatMessage{Role: "tool", Content: jsonString(s), ToolCallID: b.ID})
			default:
				return errInvalidChatRequest
			}
		}
		if hasText {
			sm.Content = jsonString(texts.String())
		}
		if hasText || len(sm.ToolCalls) > 0 {
			out.Messages = append(out.Messages, sm)
		}
	}
	return nil
}
