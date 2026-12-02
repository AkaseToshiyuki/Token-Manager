package inference

import (
	"bytes"
	"encoding/json"
)

// pi-ai replays the upstream spelling in the next assistant history item.
// Validate the projection, but send the original JSON (including explicit
// null IDs/signatures). It is replay metadata, not a generation option.
func (m *chatMessage) validReasoningReplay() bool {
	if m.Role != "assistant" {
		return m.ReasoningContent == nil && m.Reasoning == nil && m.ReasoningText == nil && m.ReasoningDetails == nil
	}
	if m.ReasoningDetails == nil {
		return true
	}
	d := json.NewDecoder(bytes.NewReader(m.ReasoningDetails))
	d.DisallowUnknownFields()
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return false
	}
	// Syntax, EOF, nesting and unique keys are checked by the outer reader.
	for i := 0; d.More(); i++ {
		var part struct {
			Type      string  `json:"type"`
			ID        *string `json:"id"`
			Format    *string `json:"format"`
			Index     *int    `json:"index"`
			Text      *string `json:"text"`
			Signature *string `json:"signature"`
			Summary   *string `json:"summary"`
			Data      *string `json:"data"`
		}
		if i >= 128 || d.Decode(&part) != nil || part.Index != nil && *part.Index < 0 {
			return false
		}
		switch part.Type {
		case "reasoning.text":
			if part.Text == nil || part.Summary != nil || part.Data != nil {
				return false
			}
		case "reasoning.summary":
			if part.Summary == nil || part.Text != nil || part.Signature != nil || part.Data != nil {
				return false
			}
		case "reasoning.encrypted":
			if part.Data == nil || part.Text != nil || part.Signature != nil || part.Summary != nil {
				return false
			}
		default:
			return false
		}
	}
	token, err := d.Token()
	return err == nil && token == json.Delim(']')
}
