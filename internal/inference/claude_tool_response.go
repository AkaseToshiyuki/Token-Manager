package inference

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Bound memory independently of the total number of SSE fragments.
const maxToolArgumentBytes = 1 << 20

func toolInput(s string) (json.RawMessage, bool) {
	if len(s) > maxToolArgumentBytes {
		return nil, false
	}
	b := bytes.TrimSpace([]byte(s))
	return b, object(b) && rejectDuplicateJSONKeys(b) == nil
}
func claudeOutputBlocks(c openAIClaudeChoice, reason string) ([]any, error) {
	var calls []chatToolCall
	if len(c.Message.ToolCalls) > 0 && json.Unmarshal(c.Message.ToolCalls, &calls) != nil {
		return nil, errInvalidUpstreamResponse
	}
	if (reason == "tool_use") != (len(calls) > 0) {
		return nil, errInvalidUpstreamResponse
	}
	// 推理类后端可能把整个 token 预算耗在推理通道上，返回 content 为 null 的合法
	// 响应（finish_reason 通常为 "length"）。这是有效的空消息，不应判为上游错误。
	if c.Message.Content == nil && len(calls) == 0 {
		return []any{}, nil
	}
	blocks := make([]any, 0, len(calls)+1)
	if c.Message.Content != nil && (*c.Message.Content != "" || len(calls) == 0) {
		blocks = append(blocks, map[string]string{"type": "text", "text": *c.Message.Content})
	}
	ids := map[string]bool{}
	for _, call := range calls {
		input, ok := toolInput(call.Function.Arguments)
		if !ok || !toolID(call.ID) || ids[call.ID] || call.Type != "function" || !validMessageName(call.Function.Name) {
			return nil, errInvalidUpstreamResponse
		}
		ids[call.ID] = true
		blocks = append(blocks, claudeUse{Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: input})
	}
	return blocks, nil
}

// Track IDs independently of ordered deltas so new parallel calls do not
// rescan the entire stream history.
type streamCallIDs map[string]struct{}

func (ids *streamCallIDs) add(id string) bool {
	if !toolID(id) {
		return false
	}
	if *ids == nil {
		*ids = make(streamCallIDs)
	}
	if _, exists := (*ids)[id]; exists {
		return false
	}
	(*ids)[id] = struct{}{}
	return true
}

type streamTool struct {
	id, name  string
	arguments strings.Builder
}
type toolDelta struct {
	Index    *int         `json:"index"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}

func (s *claudeStreamState) closeBlock() error {
	err := s.write("content_block_stop", map[string]any{"type": "content_block_stop", "index": s.blockIndex})
	s.blockIndex++
	return err
}
func (s *claudeStreamState) openTool(t *streamTool) error {
	var block any = claudeUse{Type: "tool_use", ID: t.id, Name: t.name, Input: json.RawMessage("{}")}
	if s.search != nil {
		if t.name != "web_search" {
			return errInvalidUpstreamResponse
		}
		block = serverSearchUse(t.id, json.RawMessage("{}"))
	}
	err := s.write("content_block_start", map[string]any{"type": "content_block_start", "index": s.blockIndex,
		"content_block": block})
	if err == nil {
		s.observation.delivered(s.now())
	}
	return err
}
func (s *claudeStreamState) argumentsDelta(part string) error {
	return s.write("content_block_delta", map[string]any{"type": "content_block_delta", "index": s.blockIndex, "delta": map[string]string{"type": "input_json_delta", "partial_json": part}})
}
func (s *claudeStreamState) consumeTools(raw json.RawMessage) error {
	var ds []toolDelta
	if json.Unmarshal(raw, &ds) != nil {
		return errInvalidUpstreamResponse
	}
	for _, d := range ds {
		if d.Index == nil || *d.Index < 0 || *d.Index > len(s.calls) || d.Type != "" && d.Type != "function" {
			return errInvalidUpstreamResponse
		}
		i := *d.Index
		if i == len(s.calls) {
			if !validMessageName(d.Function.Name) || !s.callIDs.add(d.ID) {
				return errInvalidUpstreamResponse
			}
			t := &streamTool{id: d.ID, name: d.Function.Name}
			s.calls = append(s.calls, t)
			if i == 0 {
				if s.textOpened {
					if err := s.closeBlock(); err != nil {
						return err
					}
				}
				if err := s.openTool(t); err != nil {
					return err
				}
			}
		}
		t := s.calls[i]
		if d.ID != "" && t.id != d.ID || d.Function.Name != "" && t.name != d.Function.Name {
			return errInvalidUpstreamResponse
		}
		part := d.Function.Arguments
		s.argumentBytes += len(part)
		if s.argumentBytes > maxToolArgumentBytes {
			return errInvalidUpstreamResponse
		}
		if part != "" {
			t.arguments.WriteString(part)
			if i == 0 {
				if err := s.argumentsDelta(part); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func (s *claudeStreamState) finishTools() error {
	// No complete block or tool_use stop reason for a truncated argument object.
	for _, t := range s.calls {
		if _, ok := toolInput(t.arguments.String()); !ok {
			return errInvalidUpstreamResponse
		}
	}
	for i, t := range s.calls {
		if i > 0 {
			if err := s.openTool(t); err != nil {
				return err
			}
			if err := s.argumentsDelta(t.arguments.String()); err != nil {
				return err
			}
		}
		if err := s.closeBlock(); err != nil {
			return err
		}
	}
	return nil
}
