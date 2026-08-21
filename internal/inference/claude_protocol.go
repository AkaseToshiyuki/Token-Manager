package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
)

type claudeRequest struct {
	Model         string          `json:"model"`
	MaxTokens     int             `json:"max_tokens"`
	Messages      []claudeMessage `json:"messages"`
	System        *string         `json:"system,omitempty"`
	Stream        bool            `json:"stream,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Metadata      *claudeMetadata `json:"metadata,omitempty"`
}

type claudeMessage struct {
	Role    string  `json:"role"`
	Content *string `json:"content"`
}

type claudeMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

func readClaudeRequest(request *http.Request) (claudeRequest, []byte, float64, error) {
	if request == nil || request.Body == nil || request.URL.RawQuery != "" || request.Header.Get("Content-Encoding") != "" {
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	raw, err := io.ReadAll(io.LimitReader(request.Body, maximumChatRequestBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maximumChatRequestBytes {
		clear(raw)
		return claudeRequest{}, nil, 0, errInvalidChatRequest
	}
	if err := rejectDuplicateJSONKeys(raw); err != nil {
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
	return parsed, raw, estimatedClaudeWork(parsed, len(raw)), nil
}

func validateClaudeRequest(request claudeRequest) error {
	if request.Model == "" || len(request.Model) > 128 || request.MaxTokens < 1 || request.MaxTokens > maximumOutputTokens ||
		len(request.Messages) == 0 || len(request.Messages) > maximumMessages {
		return errInvalidChatRequest
	}
	for _, message := range request.Messages {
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
	return float64(max(1, (rawBytes+3)/4) + min(request.MaxTokens, maximumEstimatedOutput))
}

func estimatedClaudeTokens(request claudeRequest, rawBytes int) int64 {
	return int64(max(1, (rawBytes+3)/4)) + int64(request.MaxTokens)
}

func rewriteClaudeRequest(request claudeRequest, upstreamModel string) ([]byte, error) {
	maximum := request.MaxTokens
	translated := chatRequest{
		Model: upstreamModel, Stream: request.Stream, Temperature: request.Temperature,
		TopP: request.TopP, MaxTokens: &maximum,
	}
	if request.Stream {
		translated.StreamOptions = &streamOptions{IncludeUsage: true}
	}
	translated.Messages = make([]chatMessage, 0, len(request.Messages)+1)
	if request.System != nil {
		translated.Messages = append(translated.Messages, chatMessage{Role: "system", Content: request.System})
	}
	for _, message := range request.Messages {
		translated.Messages = append(translated.Messages, chatMessage{Role: message.Role, Content: message.Content})
	}
	if len(request.StopSequences) > 0 {
		stop, err := json.Marshal(request.StopSequences)
		if err != nil {
			return nil, errInvalidChatRequest
		}
		translated.Stop = stop
	}
	if request.Metadata != nil {
		translated.User = request.Metadata.UserID
	}
	return rewriteChatModel(translated, upstreamModel)
}
