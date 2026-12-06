package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

// Only fixed, locally owned strings may leave this classifier. Upstream validation
// messages may contain credentials, model paths or entire user content blocks.
type upstreamInputError struct {
	status        int
	code, message string
}

func (e *upstreamInputError) Error() string { return e.code }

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
		Detail []struct {
			Loc  []json.RawMessage
			Type string
		}
		Error struct {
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
	// FastAPI reports typed field errors in detail, which can also contain the raw input.
	// Recognize the public field path only.
	for _, item := range envelope.Detail {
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
	var code string
	_ = json.Unmarshal(envelope.Error.Code, &code)
	switch {
	case code == "context_length_exceeded" || strings.Contains(m, "maximum context length") || strings.Contains(m, "context length exceeded"):
		return &upstreamInputError{400, "context_length_exceeded", "The input and requested output exceed the model context window."}
	case strings.Contains(m, "at most") && strings.Contains(m, "image(s)"):
		return &upstreamInputError{400, "image_limit_exceeded", "The request exceeds the model target's image count limit."}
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
