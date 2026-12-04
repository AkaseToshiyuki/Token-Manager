package inference

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

const maxToolCalls = 128

type chatTool struct {
	Type     string             `json:"type"`
	Function functionDefinition `json:"function"`
}
type functionDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}
type chatToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}
type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type namedToolChoice struct {
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

// For nested tagged unions held as RawMessage. The outer reader has
// already enforced the global size, depth and unique-key restrictions.
func strictValue(raw []byte, dst any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil && d.Decode(new(any)) == io.EOF
}
func object(raw []byte) bool { return len(raw) > 0 && raw[0] == '{' }
func toolID(s string) bool {
	return len(s) > 0 && len(s) <= 256 && strings.IndexFunc(s, func(r rune) bool { return r <= 32 || r == 127 }) < 0
}
func validChatTools(tools []chatTool, choice json.RawMessage) bool {
	if len(tools) > maxToolCalls {
		return false
	}
	names := make(map[string]bool, len(tools))
	for _, t := range tools {
		f := t.Function
		if t.Type != "function" || !validMessageName(f.Name) || names[f.Name] || len(f.Parameters) > 0 && !object(f.Parameters) {
			return false
		}
		names[f.Name] = true
	}
	if len(choice) == 0 {
		return true
	}
	var mode string
	if json.Unmarshal(choice, &mode) == nil {
		return mode == "none" || len(tools) > 0 && (mode == "auto" || mode == "required")
	}
	var selected namedToolChoice
	return strictValue(choice, &selected) && selected.Type == "function" && names[selected.Function.Name]
}

type textPart struct {
	Type string  `json:"type"`
	Text *string `json:"text"`
}

func validText(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] == '"' {
		return true
	} // already decoded as a valid JSON value
	var parts []textPart
	if raw[0] != '[' || !strictValue(raw, &parts) || len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if p.Type != "text" || p.Text == nil {
			return false
		}
	}
	return true
}
func validChatHistory(messages []chatMessage, images *chatImages) bool {
	pending := map[string]bool{}
	for _, m := range messages {
		if m.Name != nil && !validMessageName(*m.Name) || len(m.ToolCalls) > maxToolCalls || !m.validReasoningReplay() {
			return false
		}
		if m.Role == "tool" {
			if !pending[m.ToolCallID] || len(m.ToolCalls) > 0 || !validText(m.Content) {
				return false
			}
			delete(pending, m.ToolCallID)
			continue
		}
		if len(pending) != 0 || m.ToolCallID != "" {
			return false
		}
		switch m.Role {
		case "system", "developer", "assistant", "user":
		default:
			return false
		}
		if len(m.ToolCalls) > 0 {
			if m.Role != "assistant" {
				return false
			}
			for _, c := range m.ToolCalls {
				if !toolID(c.ID) || pending[c.ID] || c.Type != "function" || !validMessageName(c.Function.Name) || c.Function.Arguments == "" {
					return false
				}
				pending[c.ID] = true
			}
			if len(m.Content) == 0 || bytes.Equal(m.Content, []byte("null")) {
				continue
			}
		}
		if m.Role == "user" {
			if !images.validUserContent(m.Content) {
				return false
			}
			continue
		}
		if !validText(m.Content) {
			return false
		}
	}
	return len(pending) == 0
}
