package inference

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type openAIClaudeChoice struct {
	Message struct {
		Content   *string         `json:"content"`
		ToolCalls json.RawMessage `json:"tool_calls"`
	} `json:"message"`
	Delta struct {
		Content          *string         `json:"content"`
		Reasoning        string          `json:"reasoning"`
		ReasoningContent string          `json:"reasoning_content"`
		Role             string          `json:"role"`
		ToolCalls        json.RawMessage `json:"tool_calls"`
		FunctionCall     json.RawMessage `json:"function_call"`
	} `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type openAIClaudeDocument struct {
	Error   json.RawMessage      `json:"error"`
	ID      string               `json:"id"`
	Choices []openAIClaudeChoice `json:"choices"`
	Usage   *upstreamUsage       `json:"usage"`
}

func (c claudeResponder) forwardClaudeResponse(
	response http.ResponseWriter,
	upstream upstreamhttp.StreamingResponse,
	stream bool,
	logicalModel string,
	now func() time.Time,
	track ...*InflightRecord,
) (responseObservation, error) {
	if upstream.StatusCode == http.StatusTooManyRequests {
		return responseObservation{}, errUpstreamOverloaded
	}
	if upstream.StatusCode >= 400 && upstream.StatusCode < 500 {
		return responseObservation{}, classifyInputRejection(upstream)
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
		return c.forwardClaudeSSE(response, upstream.Body, logicalModel, now, track...)
	}
	if mediaType != "application/json" {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	return c.forwardClaudeJSON(response, upstream.Body, logicalModel, now, track...)
}

func (c claudeResponder) forwardClaudeJSON(
	response http.ResponseWriter,
	body io.Reader,
	logicalModel string,
	now func() time.Time,
	track ...*InflightRecord,
) (responseObservation, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maximumJSONResponseBytes+1))
	if len(raw) == 0 {
		return responseObservation{}, errEmptyUpstream
	}
	if err != nil || len(raw) > maximumJSONResponseBytes || rejectDuplicateJSONKeys(raw) != nil {
		clear(raw)
		return responseObservation{}, errInvalidUpstreamResponse
	}
	defer clear(raw)
	var document openAIClaudeDocument
	if err := json.Unmarshal(raw, &document); err != nil || upstreamErrorPresent(document.Error) || document.ID == "" || len(document.Choices) != 1 {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	stopReason, err := claudeStopReason(document.Choices[0].FinishReason)
	if err != nil {
		return responseObservation{}, err
	}
	content, err := claudeOutputBlocks(document.Choices[0], stopReason)
	if err != nil {
		return responseObservation{}, err
	}
	inputTokens, outputTokens, err := document.Usage.totals(false)
	if err != nil {
		return responseObservation{}, err
	}
	// 与流式路径对齐：上游可以不回 usage，此时照常出帧，仅不记账。
	usageCounts := map[string]int64{"input_tokens": inputTokens, "output_tokens": outputTokens}
	if document.Usage != nil {
		usageCounts = document.Usage.counts(inputTokens).messagesUsage(inputTokens, outputTokens)
	}
	var usage any = usageCounts
	if c.search != nil && stopReason == "tool_use" {
		use, ok := content[len(content)-1].(claudeUse)
		if !ok || use.Name != "web_search" {
			return responseObservation{}, errInvalidUpstreamResponse
		}
		if len(content) > 1 {
			if _, another := content[len(content)-2].(claudeUse); another {
				return responseObservation{}, errInvalidUpstreamResponse
			}
		}
		result := c.executeSearch(use.Name, use.Input)
		content = append(content[:len(content)-1], serverSearchUse(use.ID, use.Input), result.block(use.ID))
		if result.text != "" {
			content = append(content, map[string]string{"type": "text", "text": result.text})
		}
		stopReason = "end_turn"
		usage = c.searchUsage(usageCounts)
	}
	encoded, err := json.Marshal(map[string]any{
		"id": claudeMessageID(document.ID), "type": "message", "role": "assistant",
		"content": content,
		"model":   logicalModel, "stop_reason": stopReason, "stop_sequence": nil,
		"usage": usage,
	})
	if err != nil {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	defer clear(encoded)
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusOK)
	observation := responseObservation{
		Started:     true,
		InputTokens: inputTokens, OutputTokens: outputTokens,
		CachedInputTokens: document.Usage.cachedReadTokens(inputTokens),
		UsageObserved:     document.Usage.complete(),
	}
	if _, err := response.Write(encoded); err != nil {
		return observation, err
	}
	observation.delivered(now())
	// 非流式响应一次性到达：在途观测只有最终读数，没有中间速度。
	observeProgress(track, observation, observation.LastTokenAt)
	observation.Completed = true
	return observation, nil
}

type claudeStreamState struct {
	claudeResponder
	response      http.ResponseWriter
	logicalModel  string
	now           func() time.Time
	track         *InflightRecord
	observation   responseObservation
	id            string
	opened        bool
	finishReason  *string
	prompt        streamPromptUsage
	outputTokens  int64
	textOpened    bool
	blockIndex    int
	calls         []*streamTool
	argumentBytes int
}

func (c claudeResponder) forwardClaudeSSE(
	response http.ResponseWriter,
	body io.Reader,
	logicalModel string,
	now func() time.Time,
	track ...*InflightRecord,
) (responseObservation, error) {
	var progress *InflightRecord
	if len(track) > 0 {
		progress = track[0]
	}
	state := &claudeStreamState{claudeResponder: c, response: response, logicalModel: logicalModel, now: now, track: progress}
	done := false
	err := readDataEvents(body, func(data []byte) error {
		if bytes.Equal(data, []byte("[DONE]")) {
			if done {
				return errInvalidUpstreamResponse
			}
			done = true
			return state.finish()
		}
		if done {
			return errInvalidUpstreamResponse
		}
		return state.consume(data)
	})
	if err != nil {
		return state.observation, err
	}
	if !done {
		return state.observation, errInvalidUpstreamResponse
	}
	state.observation.Completed = true
	return state.observation, nil
}

func (state *claudeStreamState) consume(raw []byte) error {
	if uniqueWireJSON(raw) != nil {
		return errInvalidUpstreamResponse
	}
	var chunk openAIClaudeDocument
	if err := json.Unmarshal(raw, &chunk); err != nil || upstreamErrorPresent(chunk.Error) || len(chunk.Choices) > 1 {
		return errInvalidUpstreamResponse
	}
	if (!state.opened && chunk.ID == "") || (state.opened && chunk.ID != "" && chunk.ID != state.id) {
		return errInvalidUpstreamResponse
	}
	input, output, err := chunk.Usage.totals(false)
	if err != nil {
		return err
	}
	if chunk.Usage != nil {
		state.prompt.observe(chunk.Usage)
		state.observation.CachedInputTokens = state.prompt.cachedRead()
		if chunk.Usage.CompletionTokens != nil {
			state.outputTokens = output
		}
		if chunk.Usage.PromptTokens != nil && chunk.Usage.CompletionTokens != nil {
			state.observation.InputTokens = input
			state.observation.OutputTokens = output
			state.observation.UsageObserved = true
			state.observation.usageSummary = len(chunk.Choices) == 0
		} else if !state.observation.UsageObserved {
			state.observation.OutputTokens = state.outputTokens
		}
	}
	if !state.opened {
		state.id = chunk.ID
		if err := state.write("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": claudeMessageID(state.id), "type": "message", "role": "assistant", "content": []any{},
				"model": state.logicalModel, "stop_reason": nil, "stop_sequence": nil,
				"usage": state.prompt.messagesUsage(state.prompt.input, state.outputTokens),
			},
		}); err != nil {
			return err
		}

		state.opened = true
	}
	if chunk.Usage.complete() {
		state.track.observeUsage(output, input, state.now())
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	choice := chunk.Choices[0]
	if state.finishReason != nil || unsupportedClaudeField(choice.Delta.FunctionCall) ||
		choice.Delta.Role != "" && choice.Delta.Role != "assistant" {
		return errInvalidUpstreamResponse
	}
	if choice.Delta.Reasoning != "" || choice.Delta.ReasoningContent != "" {
		state.observation.delivered(state.now())
		observeProgress([]*InflightRecord{state.track}, state.observation, state.observation.LastTokenAt)
	}
	if choice.Delta.Content != nil && *choice.Delta.Content != "" {
		if len(state.calls) > 0 {
			return errInvalidUpstreamResponse
		}
		if err := state.ensureTextBlock(); err != nil {
			return err
		}
		if err := state.write("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]string{"type": "text_delta", "text": *choice.Delta.Content},
		}); err != nil {
			return err
		}
	}
	if unsupportedClaudeField(choice.Delta.ToolCalls) {
		if err := state.consumeTools(choice.Delta.ToolCalls); err != nil {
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
	if (stopReason == "tool_use") != (len(state.calls) > 0) {
		return errInvalidUpstreamResponse
	}
	counts := state.prompt.messagesUsage(state.prompt.input, state.outputTokens)
	var usage any = counts
	if state.search != nil && len(state.calls) > 0 {
		if err := state.finishSearch(); err != nil {
			return err
		}
		stopReason = "end_turn"
		usage = state.searchUsage(counts)
	} else if len(state.calls) > 0 {
		if err := state.finishTools(); err != nil {
			return err
		}
	} else {
		if err := state.ensureTextBlock(); err != nil {
			return err
		}
		if err := state.closeBlock(); err != nil {
			return err
		}
	}
	if err := state.write("message_delta", map[string]any{
		"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": usage,
	}); err != nil {
		return err
	}
	return state.write("message_stop", map[string]string{"type": "message_stop"})
}

func (s *claudeStreamState) ensureTextBlock() error {
	if s.textOpened {
		return nil
	}
	err := s.write("content_block_start", map[string]any{"type": "content_block_start", "index": s.blockIndex, "content_block": map[string]string{"type": "text", "text": ""}})
	s.textOpened = err == nil
	return err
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
	if event == "content_block_delta" {
		state.observation.delivered(state.now())
		observeProgress([]*InflightRecord{state.track}, state.observation, state.observation.LastTokenAt)
	}
	return nil
}

func claudeStopReason(reason *string) (string, error) {
	if reason == nil {
		return "", errInvalidUpstreamResponse
	}
	switch *reason {
	case "stop":
		return "end_turn", nil
	case "tool_calls":
		return "tool_use", nil
	case "length":
		return "max_tokens", nil
	case "content_filter":
		return "refusal", nil
	default:
		return "", errInvalidUpstreamResponse
	}
}
