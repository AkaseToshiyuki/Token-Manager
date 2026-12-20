package inference

import (
	"bytes"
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
	Type    string `json:"type,omitempty"`
	MaxUses *int   `json:"max_uses,omitempty"`
	// Chat Completions loads all declared function schemas eagerly.
	DeferLoading bool            `json:"defer_loading,omitempty"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema"`
	Strict       *bool           `json:"strict,omitempty"`
	Cache        *cacheHint      `json:"cache_control,omitempty"`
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

func jsonString(s string) json.RawMessage { raw, _ := marshalUpstreamJSON(s); return raw }

// emptyJSONValue 判定 content 是否为 null 或空数组。tool_result.content 是
// 可选字段，null 与 [] 均为合法的空结果，字段省略亦被接受，三种写法必须等价。
func emptyJSONValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("[]"))
}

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
		if t.Type != "" && t.Type != "custom" || t.MaxUses != nil {
			if !request.searchOnly() || t.Name != "web_search" || len(t.InputSchema) != 0 ||
				t.Description != "" || t.Strict != nil || t.DeferLoading || !t.Cache.valid() ||
				t.MaxUses != nil && *t.MaxUses < 1 || request.ToolChoice != nil && request.ToolChoice.Type == "none" {
				return errInvalidChatRequest
			}
			out.Tools = append(out.Tools, webSearchFunction())
			continue
		}
		if !object(t.InputSchema) || !t.Cache.valid() {
			return errInvalidChatRequest
		}
		if t.DeferLoading && t.Name == "DeferredToolPlaceholder" {
			continue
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
			out.ToolChoice, _ = marshalUpstreamJSON(choice)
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
		if m.Role == "system" {
			text, ok := claudeTextValue(m.Content)
			if !ok || strings.TrimSpace(text) == "" {
				return errInvalidChatRequest
			}
			out.Messages = append(out.Messages, chatMessage{Role: "system", Content: jsonString(text)})
			continue
		}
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
		var parts []userPart
		var hasImage bool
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
				// 允许 assistant 消息中 tool_use 之后的 text 块：与响应侧
				// text+tool_calls 并存语义一致，Anthropic 规范也不禁止该顺序。
				if !strictValue(block, &b) || b.Text == nil || !b.Cache.valid() {
					return errInvalidChatRequest
				}
				parts = append(parts, userPart{Type: "text", Text: b.Text})
				texts.WriteString(*b.Text)
				hasText = true
			case "image":
				part, ok := claudeImagePart(block)
				if m.Role != "user" || !ok {
					return errInvalidChatRequest
				}
				parts = append(parts, part)
				hasImage = true
			case "tool_use":
				var b claudeUse
				if m.Role != "assistant" || !strictValue(block, &b) || !object(b.Input) || !b.Cache.valid() {
					return errInvalidChatRequest
				}
				sm.ToolCalls = append(sm.ToolCalls, chatToolCall{b.ID, "function", functionCall{b.Name, string(b.Input)}})
			case "tool_result":
				var b claudeResult
				if m.Role != "user" || hasText || hasImage || !strictValue(block, &b) || !b.Cache.valid() {
					return errInvalidChatRequest
				}
				s := ""
				if len(b.Content) > 0 && !emptyJSONValue(b.Content) {
					var ok bool
					s, ok = claudeTextValue(b.Content)
					if !ok {
						resultParts, ok := claudeResultParts(b.Content)
						if !ok {
							return errInvalidChatRequest
						}
						if b.IsError {
							msg := "Tool error"
							resultParts = append([]userPart{{Type: "text", Text: &msg}}, resultParts...)
						}
						raw, _ := marshalUpstreamJSON(resultParts)
						out.Messages = append(out.Messages, chatMessage{Role: "tool", Content: raw, ToolCallID: b.ID})
						continue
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
		if hasImage {
			sm.Content, _ = marshalUpstreamJSON(parts)
		} else if hasText {
			sm.Content = jsonString(texts.String())
		}
		if hasImage || hasText || len(sm.ToolCalls) > 0 {
			out.Messages = append(out.Messages, sm)
		}
	}
	return nil
}

func claudeImagePart(block json.RawMessage) (userPart, bool) {
	var b struct {
		Type   string
		Source struct {
			Type      string
			MediaType string `json:"media_type"`
			Data      string
		}
		Cache *cacheHint `json:"cache_control"`
	}
	if !strictValue(block, &b) || b.Type != "image" || !b.Cache.valid() || b.Source.Type != "base64" {
		return userPart{}, false
	}
	return userPart{Type: "image_url", Image: &imageInput{URL: "data:" + b.Source.MediaType + ";base64," + b.Source.Data}}, true
}

func claudeResultParts(block json.RawMessage) ([]userPart, bool) {
	var blocks []json.RawMessage
	if json.Unmarshal(block, &blocks) != nil || len(blocks) == 0 || len(blocks) > maximumMessages {
		return nil, false
	}
	parts := make([]userPart, 0, len(blocks))
	for _, b := range blocks {
		var text claudeText
		if strictValue(b, &text) && text.Type == "text" && text.Text != nil && text.Cache.valid() {
			parts = append(parts, userPart{Type: "text", Text: text.Text})
		} else if img, ok := claudeImagePart(b); ok {
			parts = append(parts, img)
		} else {
			// Tool search results reference functions already supplied by the
			// client. Keep the name in the result, never register a new tool.
			var ref struct {
				Type     string `json:"type"`
				ToolName string `json:"tool_name"`
			}
			if !strictValue(b, &ref) || ref.Type != "tool_reference" || !validMessageName(ref.ToolName) {
				return nil, false
			}
			label := "Tool: " + ref.ToolName + "\n"
			parts = append(parts, userPart{Type: "text", Text: &label})
		}
	}
	return parts, true
}
