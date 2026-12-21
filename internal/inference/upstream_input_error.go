package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

// Only local messages and validated numeric limits may leave this classifier. Upstream validation
// messages may contain credentials, model paths or entire user content blocks.
type upstreamInputError struct {
	status        int
	code, message string
}

func (e *upstreamInputError) Error() string { return e.code }

// vLLM reports "At most N image(s) may be provided in one prompt."
// Match only a count adjacent to the image unit, never arbitrary numbers.
var imageLimitPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:at most|maximum of)\s+([0-9]{1,9})\s+(?:image\(s\)|images\b|image(?:\s+may be provided|[.,;]|$))`),
	regexp.MustCompile(`(?i)\b(?:max(?:imum)?(?: number of)? images|image limit)(?: per (?:prompt|request))?\s*(?:is|:|=)\s*([0-9]{1,9})\b`),
}

func imageRejection(status int, code string, messages []string) *upstreamInputError {
	rejected := code == "image_limit_exceeded" || code == "too_many_images"
	for _, message := range messages {
		for _, pattern := range imageLimitPatterns {
			if match := pattern.FindStringSubmatch(message); match != nil {
				return &upstreamInputError{status, "image_limit_exceeded", "The model target allows at most " + match[1] + " images per request."}
			}
		}
		rejected = rejected || strings.Contains(strings.ToLower(message), "too many images")
	}
	if rejected {
		return &upstreamInputError{status, "image_limit_exceeded", "The request exceeds the model target's image count limit."}
	}
	return nil
}

func classifyInputRejection(u upstreamhttp.StreamingResponse) error {
	switch u.StatusCode {
	case http.StatusRequestEntityTooLarge:
		return &upstreamInputError{413, "request_too_large", "The request exceeds the model target's size limit."}
	case http.StatusUnsupportedMediaType:
		return &upstreamInputError{415, "unsupported_media_type", "The model target does not accept this media format."}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
	default:
		return errUpstreamRejected
	}
	if u.Body == nil {
		return errUpstreamRejected
	}
	var envelope struct {
		Detail  json.RawMessage
		Message string
		Error   struct {
			Message string
			Param   string
			Code    json.RawMessage
		}
	}
	const limit = 8 << 10
	body, err := io.ReadAll(io.LimitReader(u.Body, limit+1))
	defer clear(body)
	if err != nil || len(body) > limit || json.Unmarshal(body, &envelope) != nil {
		return errUpstreamRejected
	}
	var code string
	_ = json.Unmarshal(envelope.Error.Code, &code)
	var detail string
	var fields []struct {
		Loc  []json.RawMessage
		Type string
		Msg  string
	}
	if len(envelope.Detail) > 0 && json.Unmarshal(envelope.Detail, &detail) != nil {
		_ = json.Unmarshal(envelope.Detail, &fields)
	}
	// FastAPI may also include the entire raw input. Never inspect or forward it.
	messages := []string{envelope.Error.Message, envelope.Message, detail}
	for _, item := range fields {
		messages = append(messages, item.Msg)
	}
	if e := imageRejection(u.StatusCode, code, messages); e != nil {
		return e
	}
	for _, item := range fields {
		if u.StatusCode != 422 || item.Type == "" || len(item.Loc) < 2 {
			continue
		}
		var location, param string
		if json.Unmarshal(item.Loc[0], &location) == nil && location == "body" && json.Unmarshal(item.Loc[1], &param) == nil {
			if e := knownFieldError(param); e != nil {
				return e
			}
		}
	}
	m := strings.ToLower(envelope.Error.Message)
	switch {
	case code == "context_length_exceeded" || strings.Contains(m, "maximum context length") || strings.Contains(m, "context length exceeded"):
		return &upstreamInputError{400, "context_length_exceeded", "The input and requested output exceed the model context window."}
	case strings.Contains(m, "at most") && strings.Contains(m, "video(s)"):
		return &upstreamInputError{400, "video_limit_exceeded", "The request exceeds the model target's video count limit."}
	case envelope.Error.Param == "max_tokens" || envelope.Error.Param == "max_completion_tokens" || strings.Contains(m, "max_tokens") && strings.Contains(m, "too large"):
		return &upstreamInputError{400, "invalid_output_token_limit", "The requested output token limit is outside the model target's range."}
	case envelope.Error.Param == "image_url" || envelope.Error.Param == "video_url":
		return &upstreamInputError{400, "invalid_media_input", "The model target could not process the supplied media."}
	case envelope.Error.Param == "temperature" || envelope.Error.Param == "top_p":
		return &upstreamInputError{400, "invalid_sampling_parameter", "The model target rejected the sampling parameter " + envelope.Error.Param + "."}
	}
	if !strings.Contains(m, "--") {
		if e := knownFieldError(envelope.Error.Param); e != nil {
			return e
		}
	}
	return errUpstreamRejected
}

func knownFieldError(param string) *upstreamInputError {
	switch param {
	case "messages", "tools", "tool_choice", "response_format", "reasoning_effort", "max_tokens", "max_completion_tokens", "temperature", "top_p":
		return &upstreamInputError{400, "invalid_request_parameter", "The model target rejected the request field " + param + "."}
	}
	return nil
}
