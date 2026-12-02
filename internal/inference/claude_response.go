package inference

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type openAIClaudeChoice struct {
	Message struct {
		Content   *string         `json:"content"`
		ToolCalls json.RawMessage `json:"tool_calls"`
	} `json:"message"`
	Delta struct {
		Content      *string         `json:"content"`
		Role         string          `json:"role"`
		ToolCalls    json.RawMessage `json:"tool_calls"`
		FunctionCall json.RawMessage `json:"function_call"`
	} `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type openAIClaudeUsage struct {
	PromptTokens     *int64 `json:"prompt_tokens"`
	CompletionTokens *int64 `json:"completion_tokens"`
}

type openAIClaudeDocument struct {
	ID      string               `json:"id"`
	Choices []openAIClaudeChoice `json:"choices"`
	Usage   *openAIClaudeUsage   `json:"usage"`
}

func forwardClaudeResponse(
	response http.ResponseWriter,
	upstream upstreamhttp.StreamingResponse,
	stream bool,
	logicalModel string,
	now func() time.Time,
) (responseObservation, error) {
	if upstream.StatusCode == http.StatusTooManyRequests {
		return responseObservation{}, errUpstreamOverloaded
	}
	if upstream.StatusCode >= 400 && upstream.StatusCode < 500 {
		return responseObservation{}, errUpstreamRejected
	}
	if upstream.StatusCode != http.StatusOK {
		return responseObservation{}, errUpstreamFailed
	}
	mediaType, _, err := mime.ParseMediaType(upstream.Header.Get("Content-Type"))
	if err != nil {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	if stream {
		if mediaType != "text/event-stream" {
			return responseObservation{}, errInvalidUpstreamResponse
		}
		return forwardClaudeSSE(response, upstream.Body, logicalModel, now)
	}
	if mediaType != "application/json" {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	return forwardClaudeJSON(response, upstream.Body, logicalModel, now)
}

func forwardClaudeJSON(
	response http.ResponseWriter,
	body io.Reader,
	logicalModel string,
	now func() time.Time,
) (responseObservation, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maximumJSONResponseBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maximumJSONResponseBytes || rejectDuplicateJSONKeys(raw) != nil {
		clear(raw)
		return responseObservation{}, errInvalidUpstreamResponse
	}
	defer clear(raw)
	var document openAIClaudeDocument
	if err := json.Unmarshal(raw, &document); err != nil || document.ID == "" || len(document.Choices) != 1 ||
		document.Choices[0].Message.Content == nil || unsupportedClaudeField(document.Choices[0].Message.ToolCalls) {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	stopReason, err := claudeStopReason(document.Choices[0].FinishReason)
	if err != nil {
		return responseObservation{}, err
	}
	inputTokens, outputTokens, err := claudeUsage(document.Usage, true)
	if err != nil {
		return responseObservation{}, err
	}
	encoded, err := json.Marshal(map[string]any{
		"id": claudeMessageID(document.ID), "type": "message", "role": "assistant",
		"content": []map[string]string{{"type": "text", "text": *document.Choices[0].Message.Content}},
		"model":   logicalModel, "stop_reason": stopReason, "stop_sequence": nil,
		"usage": map[string]int64{"input_tokens": inputTokens, "output_tokens": outputTokens},
	})
	if err != nil {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	defer clear(encoded)
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusOK)
	first := now()
	observation := responseObservation{
		Started: true, FirstTokenAt: first,
		InputTokens: inputTokens, OutputTokens: outputTokens, UsageObserved: true,
	}
	if _, err := response.Write(encoded); err != nil {
		return observation, err
	}
	observation.Completed = true
	return observation, nil
}

type claudeStreamState struct {
	response       http.ResponseWriter
	logicalModel   string
	now            func() time.Time
	observation    responseObservation
	id             string
	opened         bool
	finishReason   *string
	inputTokens    int64
	outputTokens   int64
	inputObserved  bool
	outputObserved bool
}

func forwardClaudeSSE(
	response http.ResponseWriter,
	body io.Reader,
	logicalModel string,
	now func() time.Time,
) (responseObservation, error) {
	state := &claudeStreamState{response: response, logicalModel: logicalModel, now: now}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maximumSSEEventBytes)
	lines := make([]string, 0, 2)
	eventBytes, totalBytes := 0, 0
	done := false
	process := func() error {
		if len(lines) == 0 {
			eventBytes = 0
			return nil
		}
		dataLines := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.HasPrefix(line, ":") {
				continue
			}
			if !strings.HasPrefix(line, "data:") {
				return errInvalidUpstreamResponse
			}
			value := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(value, " ") {
				value = value[1:]
			}
			dataLines = append(dataLines, value)
		}
		lines = lines[:0]
		eventBytes = 0
		if len(dataLines) == 0 {
			return nil
		}
		data := strings.Join(dataLines, "\n")
		if data == "[DONE]" {
			if done {
				return errInvalidUpstreamResponse
			}
			done = true
			return state.finish()
		}
		if done {
			return errInvalidUpstreamResponse
		}
		return state.consume([]byte(data))
	}
	for scanner.Scan() {
		line := scanner.Text()
		consumed := len(line) + 1
		totalBytes += consumed
		eventBytes += consumed
		if totalBytes > maximumSSEResponseBytes || eventBytes > maximumSSEEventBytes {
			return state.observation, errInvalidUpstreamResponse
		}
		if line == "" {
			if err := process(); err != nil {
				return state.observation, err
			}
			continue
		}
		lines = append(lines, line)
	}
	if scanner.Err() != nil {
		return state.observation, errInvalidUpstreamResponse
	}
	if len(lines) > 0 {
		if err := process(); err != nil {
			return state.observation, err
		}
	}
	if !done {
		return state.observation, errInvalidUpstreamResponse
	}
	state.observation.Completed = true
	state.observation.InputTokens = state.inputTokens
	state.observation.OutputTokens = state.outputTokens
	state.observation.UsageObserved = state.inputObserved && state.outputObserved
	return state.observation, nil
}

func (state *claudeStreamState) consume(raw []byte) error {
	if rejectDuplicateJSONKeys(raw) != nil {
		return errInvalidUpstreamResponse
	}
	var chunk openAIClaudeDocument
	if err := json.Unmarshal(raw, &chunk); err != nil || len(chunk.Choices) > 1 {
		return errInvalidUpstreamResponse
	}
	if !state.opened {
		if chunk.ID == "" {
			return errInvalidUpstreamResponse
		}
		state.id = chunk.ID
		input, output, err := claudeUsage(chunk.Usage, false)
		if err != nil {
			return err
		}
		state.inputTokens, state.outputTokens = input, output
		if chunk.Usage != nil {
			state.inputObserved = chunk.Usage.PromptTokens != nil
			state.outputObserved = chunk.Usage.CompletionTokens != nil
		}
		state.observeUsage()
		if err := state.write("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": claudeMessageID(state.id), "type": "message", "role": "assistant", "content": []any{},
				"model": state.logicalModel, "stop_reason": nil, "stop_sequence": nil,
				"usage": map[string]int64{"input_tokens": state.inputTokens, "output_tokens": state.outputTokens},
			},
		}); err != nil {
			return err
		}
		if err := state.write("content_block_start", map[string]any{
			"type": "content_block_start", "index": 0,
			"content_block": map[string]string{"type": "text", "text": ""},
		}); err != nil {
			return err
		}
		state.opened = true
	}
	if chunk.ID != "" && chunk.ID != state.id {
		return errInvalidUpstreamResponse
	}
	input, output, err := claudeUsage(chunk.Usage, false)
	if err != nil {
		return err
	}
	if input > 0 {
		state.inputTokens = input
	}
	if output > state.outputTokens {
		state.outputTokens = output
	}
	if chunk.Usage != nil {
		state.inputObserved = state.inputObserved || chunk.Usage.PromptTokens != nil
		state.outputObserved = state.outputObserved || chunk.Usage.CompletionTokens != nil
	}
	state.observeUsage()
	if len(chunk.Choices) == 0 {
		return nil
	}
	choice := chunk.Choices[0]
	if unsupportedClaudeField(choice.Delta.ToolCalls) || unsupportedClaudeField(choice.Delta.FunctionCall) ||
		choice.Delta.Role != "" && choice.Delta.Role != "assistant" {
		return errInvalidUpstreamResponse
	}
	if choice.Delta.Content != nil && *choice.Delta.Content != "" {
		if err := state.write("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]string{"type": "text_delta", "text": *choice.Delta.Content},
		}); err != nil {
			return err
		}
	}
	if choice.FinishReason != nil {
		if state.finishReason != nil {
			return errInvalidUpstreamResponse
		}
		state.finishReason = choice.FinishReason
	}
	return nil
}

func (state *claudeStreamState) observeUsage() {
	state.observation.InputTokens = state.inputTokens
	state.observation.OutputTokens = state.outputTokens
	state.observation.UsageObserved = state.inputObserved && state.outputObserved
}

func unsupportedClaudeField(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("[]"))
}

func claudeMessageID(upstreamID string) string {
	digest := sha256.Sum256([]byte(upstreamID))
	return "msg_" + hex.EncodeToString(digest[:16])
}

func (state *claudeStreamState) finish() error {
	if !state.opened || state.finishReason == nil {
		return errInvalidUpstreamResponse
	}
	stopReason, err := claudeStopReason(state.finishReason)
	if err != nil {
		return err
	}
	if err := state.write("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}); err != nil {
		return err
	}
	if err := state.write("message_delta", map[string]any{
		"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]int64{"input_tokens": state.inputTokens, "output_tokens": state.outputTokens},
	}); err != nil {
		return err
	}
	return state.write("message_stop", map[string]string{"type": "message_stop"})
}

func (state *claudeStreamState) write(event string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return errInvalidUpstreamResponse
	}
	defer clear(data)
	if !state.observation.Started {
		state.response.Header().Set("Content-Type", "text/event-stream")
		state.response.Header().Set("Cache-Control", "no-store")
		state.response.Header().Set("X-Accel-Buffering", "no")
		state.response.WriteHeader(http.StatusOK)
		state.observation.Started = true
		state.observation.FirstTokenAt = state.now()
	}
	payload := append([]byte("event: "+event+"\ndata: "), data...)
	payload = append(payload, '\n', '\n')
	defer clear(payload)
	if _, err := state.response.Write(payload); err != nil {
		return err
	}
	if err := http.NewResponseController(state.response).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

func claudeUsage(usage *openAIClaudeUsage, required bool) (int64, int64, error) {
	if usage == nil {
		if required {
			return 0, 0, errInvalidUpstreamResponse
		}
		return 0, 0, nil
	}
	if usage.PromptTokens != nil && *usage.PromptTokens < 0 || usage.CompletionTokens != nil && *usage.CompletionTokens < 0 {
		return 0, 0, errInvalidUpstreamResponse
	}
	if required && (usage.PromptTokens == nil || usage.CompletionTokens == nil) {
		return 0, 0, errInvalidUpstreamResponse
	}
	var input, output int64
	if usage.PromptTokens != nil {
		input = *usage.PromptTokens
	}
	if usage.CompletionTokens != nil {
		output = *usage.CompletionTokens
	}
	if input > metering.MaximumMeteredTokens || output > metering.MaximumMeteredTokens {
		return 0, 0, errInvalidUpstreamResponse
	}
	return input, output, nil
}

func claudeStopReason(reason *string) (string, error) {
	if reason == nil {
		return "", errInvalidUpstreamResponse
	}
	switch *reason {
	case "stop":
		return "end_turn", nil
	case "length":
		return "max_tokens", nil
	case "content_filter":
		return "refusal", nil
	default:
		return "", errInvalidUpstreamResponse
	}
}
