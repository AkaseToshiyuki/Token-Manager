package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const (
	alternateWaitLimit = 120 * time.Second
	alternateHeartbeat = 5 * time.Second
	maxOpeningEvents   = 8
	maxOpeningBytes    = 32 << 10
)

var errEmptyUpstream = fmt.Errorf("%w: upstream closed before model output", errInvalidUpstreamResponse)

func transientTransportFailure(err error, status int) bool {
	if errors.Is(err, errEmptyUpstream) {
		return true
	}
	if status != 0 {
		return false
	}
	code, _ := upstreamhttp.CodeOf(err)
	switch code {
	case upstreamhttp.CodeConnectFailed, upstreamhttp.CodeTimeout, upstreamhttp.CodeRequestFailed, upstreamhttp.CodeResolveFailed:
		return true
	}
	return false
}

// A backend can have several physical models. Exclude the entire failed
// backend, including after a catalog refresh while waiting for a slot.
func eligibleCandidates(model catalog.DispatchModel, failed string) []scheduler.Candidate {
	pool := schedulerCandidates(model)
	if failed == "" {
		return pool
	}
	out := pool[:0]
	for _, candidate := range pool {
		if candidate.BackendID != failed {
			out = append(out, candidate)
		}
	}
	return out
}

// Both attempts use the same gate. All three protocols consume Chat SSE; staging
// before translation avoids leaking a stale message ID or response.created.
type failoverStream struct {
	io.Reader
	continuousUsage bool
}

func (s failoverStream) readEvents(consume func([]byte) error) error {
	var pending [][]byte
	total := 0
	released := false
	defer func() {
		for _, frame := range pending {
			clear(frame)
		}
	}()
	err := scanDataEvents(s.Reader, func(data []byte) error {
		if released {
			return consume(data)
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			return errEmptyUpstream
		}
		if len(pending) < maxOpeningEvents && total+len(data) <= maxOpeningBytes && s.emptyOpening(data) {
			pending = append(pending, bytes.Clone(data))
			total += len(data)
			return nil
		}
		released = true
		for _, frame := range pending {
			if err := consume(frame); err != nil {
				return err
			}
			clear(frame)
		}
		pending = nil
		return consume(data)
	})
	if !released && (err == nil || errors.Is(err, errStreamRead)) {
		return errEmptyUpstream
	}
	return err
}

// Only hold recognized, empty assistant metadata. Unknown fields in a delta,
// tool calls, reasoning, finish reasons and usage receipts close the replay window.
func (s failoverStream) emptyOpening(data []byte) bool {
	var chunk struct {
		Error   json.RawMessage
		Usage   json.RawMessage
		Choices []struct {
			Delta  map[string]json.RawMessage
			Finish json.RawMessage `json:"finish_reason"`
		}
	}
	if uniqueWireJSON(data) != nil || json.Unmarshal(data, &chunk) != nil || upstreamErrorPresent(chunk.Error) || len(chunk.Choices) != 1 {
		return false
	}
	// vLLM reports prompt tokens on its empty role delta. This is a progress
	// sample, not a standalone receipt, and must not bill a failed attempt.
	if len(chunk.Usage) > 0 && string(chunk.Usage) != "null" {
		usage, err := decodeUsage(chunk.Usage)
		if !s.continuousUsage || err != nil || !usage.complete() {
			return false
		}
		if _, out, err := usage.totals(true); err != nil || out != 0 {
			return false
		}
	}
	choice := chunk.Choices[0]
	if choice.Delta == nil || (len(choice.Finish) > 0 && !bytes.Equal(choice.Finish, []byte("null"))) {
		return false
	}
	for key, value := range choice.Delta {
		switch key {
		case "role":
			if string(value) != `"assistant"` {
				return false
			}
		case "content", "reasoning", "reasoning_content", "reasoning_text", "refusal":
			if string(value) != `""` && string(value) != "null" {
				return false
			}
		case "tool_calls", "reasoning_details":
			if string(value) != "[]" && string(value) != "null" {
				return false
			}
		case "function_call":
			if string(value) != "null" {
				return false
			}
		default:
			return false
		}
	}
	return true
}
