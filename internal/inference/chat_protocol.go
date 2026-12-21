package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const (
	maximumRequestBytes     = upstreamhttp.MaxClientInferenceBodyBytes
	maximumMessages         = 1024
	maximumMessageNameBytes = 64
	maximumStopSequences    = 4
	maximumStopBytes        = 1024
	maximumUserBytes        = 256
	maximumOutputTokens     = 1_000_000
	defaultEstimatedOutput  = 512
	maximumEstimatedOutput  = 4096
)

var errInvalidChatRequest = errors.New("invalid chat request")

type clientThinking struct {
	Type string `json:"type"`
}
type clientReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}
type chatRequest struct {
	patchTool           bool
	responseNames       map[string]responseToolName
	ClientThinking      *clientThinking  `json:"thinking,omitempty"`
	ClientReasoning     *clientReasoning `json:"reasoning,omitempty"`
	media               chatMedia
	continuousUsage     bool
	PromptCacheKey      string            `json:"prompt_cache_key,omitempty"`
	ThinkingTokenBudget *int              `json:"thinking_token_budget,omitempty"`
	ThinkingBudget      *int              `json:"thinking_budget_tokens,omitempty"`
	ReasoningEffort     string            `json:"reasoning_effort,omitempty"`
	EnableThinking      *bool             `json:"enable_thinking,omitempty"`
	Template            *thinkingTemplate `json:"chat_template_kwargs,omitempty"`
	Model               string            `json:"model"`
	Messages            []chatMessage     `json:"messages"`
	Stream              bool              `json:"stream,omitempty"`
	Temperature         *float64          `json:"temperature,omitempty"`
	TopP                *float64          `json:"top_p,omitempty"`
	TopK                *int              `json:"top_k,omitempty"`
	MaxTokens           *int              `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int              `json:"max_completion_tokens,omitempty"`
	Stop                json.RawMessage   `json:"stop,omitempty"`
	N                   *int              `json:"n,omitempty"`
	PresencePenalty     *float64          `json:"presence_penalty,omitempty"`
	FrequencyPenalty    *float64          `json:"frequency_penalty,omitempty"`
	Seed                *int64            `json:"seed,omitempty"`
	User                string            `json:"user,omitempty"`
	StreamOptions       *streamOptions    `json:"stream_options,omitempty"`
	Tools               []chatTool        `json:"tools,omitempty"`
	ToolChoice          json.RawMessage   `json:"tool_choice,omitempty"`
	ParallelToolCalls   *bool             `json:"parallel_tool_calls,omitempty"`
	Store               *bool             `json:"store,omitempty"`
}

type chatMessage struct {
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content"`
	Name             *string         `json:"name,omitempty"`
	ToolCalls        []chatToolCall  `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	ReasoningContent *string         `json:"reasoning_content,omitempty"`
	Reasoning        *string         `json:"reasoning,omitempty"`
	ReasoningText    *string         `json:"reasoning_text,omitempty"`
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
}

func (r chatRequest) usesTools() bool {
	if len(r.Tools) > 0 {
		return true
	}
	for _, m := range r.Messages {
		if m.Role == "tool" || len(m.ToolCalls) > 0 {
			return true
		}
	}
	return false
}

type streamOptions struct {
	IncludeUsage    bool `json:"include_usage,omitempty"`
	ContinuousUsage bool `json:"continuous_usage_stats,omitempty"`
}

type requestSizeError struct {
	stage       string
	size, limit int64
}

func (e *requestSizeError) Error() string { return "request exceeds gateway size limit" }

// All three inference protocols share the same wire limit. Content-Length
// allows an early rejection but never replaces bounding the actual read.
func readInferenceBody(request *http.Request) ([]byte, error) {
	if request == nil || request.Body == nil || request.URL.RawQuery != "" || request.Header.Get("Content-Encoding") != "" {
		return nil, errInvalidChatRequest
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return nil, errInvalidChatRequest
	}
	if request.ContentLength > maximumRequestBytes {
		return nil, &requestSizeError{"content_length", request.ContentLength, maximumRequestBytes}
	}
	return readBoundedInferenceBody(request.Body, maximumRequestBytes)
}

func readBoundedInferenceBody(body io.Reader, limit int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if int64(len(raw)) > limit {
		clear(raw)
		return nil, &requestSizeError{"read", int64(len(raw)), limit}
	}
	if err != nil || len(raw) == 0 {
		clear(raw)
		return nil, errInvalidChatRequest
	}
	return raw, nil
}

func readChatRequest(request *http.Request) (chatRequest, []byte, float64, error) {
	raw, err := readInferenceBody(request)
	if err != nil {
		return chatRequest{}, nil, 0, err
	}
	if err := walkJSON(raw, shapeRequest); err != nil {
		clear(raw)
		return chatRequest{}, nil, 0, errInvalidChatRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var parsed chatRequest
	if err := decoder.Decode(&parsed); err != nil {
		clear(raw)
		return chatRequest{}, nil, 0, errInvalidChatRequest
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		clear(raw)
		return chatRequest{}, nil, 0, errInvalidChatRequest
	}
	if err := validateChatRequest(&parsed); err != nil {
		clear(raw)
		return chatRequest{}, nil, 0, err
	}
	return parsed, raw, estimatedChatWork(parsed, len(raw)), nil
}

func validateChatRequest(request *chatRequest) error {
	request.media = chatMedia{}
	if len(request.PromptCacheKey) > 512 || !normalizeClientThinking(request) || !validThinking(*request) {
		return errInvalidChatRequest
	}
	if request.Model == "" || len(request.Model) > 128 || len(request.Messages) == 0 || len(request.Messages) > maximumMessages {
		return errInvalidChatRequest
	}
	if request.Store != nil && *request.Store || !validChatTools(request.Tools, request.ToolChoice) || !validChatHistory(request.Messages, &request.media) {
		return errInvalidChatRequest
	}
	if request.Temperature != nil && (!finiteRange(*request.Temperature, 0, 2)) ||
		request.TopP != nil && (!finiteRange(*request.TopP, 0, 1)) ||
		request.TopK != nil && (*request.TopK < 1 || *request.TopK > 65536) ||
		request.PresencePenalty != nil && (!finiteRange(*request.PresencePenalty, -2, 2)) ||
		request.FrequencyPenalty != nil && (!finiteRange(*request.FrequencyPenalty, -2, 2)) {
		return errInvalidChatRequest
	}
	if request.MaxTokens != nil && (*request.MaxTokens < 1 || *request.MaxTokens > maximumOutputTokens) ||
		request.MaxCompletionTokens != nil && (*request.MaxCompletionTokens < 1 || *request.MaxCompletionTokens > maximumOutputTokens) ||
		request.MaxTokens != nil && request.MaxCompletionTokens != nil ||
		request.N != nil && *request.N != 1 || len(request.User) > maximumUserBytes ||
		request.StreamOptions != nil && !request.Stream {
		return errInvalidChatRequest
	}
	if len(request.Stop) > 0 {
		if err := validateStop(request.Stop); err != nil {
			return err
		}
	}
	return nil
}

func validMessageName(value string) bool {
	if len(value) == 0 || len(value) > maximumMessageNameBytes {
		return false
	}
	for index := range len(value) {
		character := value[index]
		if character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' ||
			character >= '0' && character <= '9' || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
}

func validateStop(raw json.RawMessage) error {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if len(single) == 0 || len(single) > maximumStopBytes {
			return errInvalidChatRequest
		}
		return nil
	}
	var multiple []string
	if err := json.Unmarshal(raw, &multiple); err != nil || len(multiple) == 0 || len(multiple) > maximumStopSequences {
		return errInvalidChatRequest
	}
	for _, value := range multiple {
		if len(value) == 0 || len(value) > maximumStopBytes {
			return errInvalidChatRequest
		}
	}
	return nil
}

type tokenEstimate struct {
	input, output int64
}

func estimateTokens(media chatMedia, rawBytes, output int) tokenEstimate {
	input := max(1, (rawBytes-media.encodedBytes+3)/4) + media.estimatedTokens
	return tokenEstimate{input: int64(input), output: int64(output)}
}

func (e tokenEstimate) total() int64 { return e.input + e.output }

func (e tokenEstimate) work() float64 {
	return float64(e.input + min(e.output, maximumEstimatedOutput))
}

func estimatedChatWork(request chatRequest, rawBytes int) float64 {
	return estimatedChatTokens(request, rawBytes).work()
}

func estimatedChatTokens(request chatRequest, rawBytes int) tokenEstimate {
	output := defaultEstimatedOutput
	if request.MaxTokens != nil {
		output = *request.MaxTokens
	}
	if request.MaxCompletionTokens != nil {
		output = *request.MaxCompletionTokens
	}
	return estimateTokens(request.media, rawBytes, output)
}

// Upstream JSON travels as application/json, never inline in HTML. Use this
// for translated RawMessages too: the final encoder cannot undo prior escapes.
func marshalUpstreamJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func rewriteChatModel(request chatRequest, upstreamModel string) ([]byte, error) {
	if strings.TrimSpace(upstreamModel) == "" {
		return nil, errInvalidChatRequest
	}
	request.PromptCacheKey = ""
	request.Model = upstreamModel
	return encodeChatBody(request, upstreamhttp.MaxInferenceBodyBytes)
}

func encodeChatBody(request chatRequest, limit int) ([]byte, error) {
	encoded, err := marshalUpstreamJSON(request)
	if len(encoded) > limit {
		clear(encoded)
		return nil, &requestSizeError{"rewrite", int64(len(encoded)), int64(limit)}
	}
	if err != nil || len(encoded) == 0 {
		clear(encoded)
		return nil, fmt.Errorf("%w: encode upstream request", errInvalidChatRequest)
	}
	return encoded, nil
}

func rewriteChatUpstreamRequest(request chatRequest, upstreamModel string) ([]byte, error) {
	if request.Stream {
		request.StreamOptions = &streamOptions{IncludeUsage: true, ContinuousUsage: request.continuousUsage}
	}
	return rewriteChatModel(request, upstreamModel)
}

func finiteRange(value, minimum, maximum float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= minimum && value <= maximum
}

func rejectDuplicateJSONKeys(raw []byte) error {
	return walkJSON(raw, shapeOpaque)
}

// Keep request-only collection limits in the existing token walk. Applying
// them by key name alone would also reject valid tool arguments and schemas.
type jsonShape uint8

const (
	shapeOpaque jsonShape = iota
	shapeRequest
	shapeMessages
	shapeMessage
	shapeContent
	shapePart
	shapeTools
	shapeStop
)

func (s jsonShape) field(key string) jsonShape {
	switch s {
	case shapeRequest:
		switch {
		case strings.EqualFold(key, "messages"):
			return shapeMessages
		case strings.EqualFold(key, "tools"):
			return shapeTools
		case strings.EqualFold(key, "stop"), strings.EqualFold(key, "stop_sequences"):
			return shapeStop
		case strings.EqualFold(key, "system"):
			return shapeContent
		}
	case shapeMessage:
		if strings.EqualFold(key, "tool_calls") || strings.EqualFold(key, "reasoning_details") {
			return shapeTools
		}
		if strings.EqualFold(key, "content") {
			return shapeContent
		}
	case shapePart:
		if strings.EqualFold(key, "content") {
			return shapeContent
		}
	}
	return shapeOpaque
}

func (s jsonShape) array() (int, jsonShape) {
	switch s {
	case shapeMessages:
		return maximumMessages, shapeMessage
	case shapeContent:
		return maximumMessages, shapePart
	case shapeTools:
		return maxToolCalls, shapeOpaque
	case shapeStop:
		return maximumStopSequences, shapeOpaque
	default:
		return 0, shapeOpaque
	}
}

func walkJSON(raw []byte, root jsonShape) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var walk func(int, jsonShape) error
	walk = func(depth int, shape jsonShape) error {
		if depth > 64 {
			return errInvalidChatRequest
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]struct{})
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok {
					return errInvalidChatRequest
				}
				if _, duplicate := seen[key]; duplicate {
					return errInvalidChatRequest
				}
				seen[key] = struct{}{}
				if err := walk(depth+1, shape.field(key)); err != nil {
					return err
				}
			}
			closing, err := decoder.Token()
			if err != nil || closing != json.Delim('}') {
				return errInvalidChatRequest
			}
		case '[':
			limit, child := shape.array()
			for count := 0; decoder.More(); count++ {
				if limit != 0 && count >= limit {
					return errInvalidChatRequest
				}
				if err := walk(depth+1, child); err != nil {
					return err
				}
			}
			closing, err := decoder.Token()
			if err != nil || closing != json.Delim(']') {
				return errInvalidChatRequest
			}
		default:
			return errInvalidChatRequest
		}
		return nil
	}
	if err := walk(0, root); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errInvalidChatRequest
	}
	return nil
}
