package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

type claudeOutputConfig struct {
	Effort string `json:"effort"`
}

type claudeRequest struct {
	Thinking      *clientThinking     `json:"thinking,omitempty"`
	OutputConfig  *claudeOutputConfig `json:"output_config,omitempty"`
	Model         string              `json:"model"`
	MaxTokens     int                 `json:"max_tokens"`
	Messages      []claudeMessage     `json:"messages"`
	System        json.RawMessage     `json:"system,omitempty"`
	Tools         []claudeTool        `json:"tools,omitempty"`
	ToolChoice    *claudeToolChoice   `json:"tool_choice,omitempty"`
	translated    chatRequest
	Stream        bool            `json:"stream,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Metadata      *claudeMetadata `json:"metadata,omitempty"`
}

type claudeMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type claudeMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

func readClaudeRequest(request *http.Request) (claudeRequest, []byte, float64, error) {
	raw, err := readInferenceBody(request)
	if err != nil {
		return claudeRequest{}, nil, 0, err
	}
	if err := walkJSON(raw, shapeRequest); err != nil {
		clear(raw)
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var parsed claudeRequest
	if err := decoder.Decode(&parsed); err != nil {
		clear(raw)
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) || validateClaudeRequest(parsed) != nil {
		clear(raw)
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	parsed.translated, err = translateClaude(parsed)
	if err != nil {
		clear(raw)
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	return parsed, raw, estimatedClaudeWork(parsed, len(raw)), nil
}

func validateClaudeRequest(request claudeRequest) error {
	if request.Model == "" || len(request.Model) > 128 || request.MaxTokens < 1 || request.MaxTokens > maximumOutputTokens ||
		len(request.Messages) == 0 || len(request.Messages) > maximumMessages {
		return errInvalidChatRequest
	}
	for i, message := range request.Messages {
		// Desktop appends tool instructions after a user turn. Keep these
		// separate from the initial system prompt and in their original order.
		if i > 0 && message.Role == "system" {
			continue
		}
		if message.Role != "user" && message.Role != "assistant" || message.Content == nil {
			return errInvalidChatRequest
		}
	}
	if request.Temperature != nil && !finiteRange(*request.Temperature, 0, 1) ||
		request.TopP != nil && !finiteRange(*request.TopP, 0, 1) || len(request.StopSequences) > maximumStopSequences {
		return errInvalidChatRequest
	}
	for _, stop := range request.StopSequences {
		if len(stop) == 0 || len(stop) > maximumStopBytes {
			return errInvalidChatRequest
		}
	}
	if request.Metadata != nil && len(request.Metadata.UserID) > maximumUserBytes {
		return errInvalidChatRequest
	}
	return nil
}

func estimatedClaudeWork(request claudeRequest, rawBytes int) float64 {
	return estimatedClaudeTokens(request, rawBytes).work()
}

func estimatedClaudeTokens(request claudeRequest, rawBytes int) tokenEstimate {
	return estimateTokens(request.translated.media, rawBytes, request.MaxTokens)
}

func translateClaude(request claudeRequest) (chatRequest, error) {
	maximum := request.MaxTokens
	translated := chatRequest{
		Model: request.Model, Stream: request.Stream, Temperature: request.Temperature,
		TopP: request.TopP, MaxTokens: &maximum,
	}
	// Desktop negotiates adaptive thinking separately from the effort level.
	// Keep omitted settings unset until the physical target is known.
	if t := request.Thinking; t != nil {
		switch t.Type {
		case "adaptive", "enabled":
			translated.ClientThinking = &clientThinking{Type: "enabled"}
		case "disabled":
			translated.ClientThinking = t
		default:
			return chatRequest{}, errInvalidChatRequest
		}
	}
	if o := request.OutputConfig; o != nil {
		translated.ReasoningEffort = o.Effort
	}
	if !normalizeClientThinking(&translated) || !validThinking(translated) {
		return chatRequest{}, errInvalidChatRequest
	}
	// Messages expresses an explicit opt-out via thinking.type only.
	if request.OutputConfig != nil {
		switch translated.ReasoningEffort {
		case "", "off", "none":
			return chatRequest{}, errInvalidChatRequest
		}
	}
	if request.Stream {
		translated.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	translated.Messages = make([]chatMessage, 0, len(request.Messages)+1)
	if err := translateClaudeTools(request, &translated); err != nil {
		return chatRequest{}, err
	}
	if len(request.StopSequences) > 0 {
		stop, err := marshalUpstreamJSON(request.StopSequences)
		if err != nil {
			return chatRequest{}, errInvalidChatRequest
		}
		translated.Stop = stop
	}
	if request.Metadata != nil {
		translated.User = request.Metadata.UserID
	}
	// The incoming Messages limit excludes its optional system instruction.
	// Validate tool correlation after expansion without rejecting a previously
	// valid 1024-message text request just because system is prepended.
	translated.Messages = projectToolMedia(translated.Messages)
	if len(translated.Messages) > maximumMessages+1 || !validChatTools(translated.Tools, translated.ToolChoice) || !validChatHistory(translated.Messages, &translated.media) {
		return chatRequest{}, errInvalidChatRequest
	}
	return translated, nil
}
