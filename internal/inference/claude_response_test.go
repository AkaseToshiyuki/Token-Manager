package inference

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

func TestForwardClaudeJSONMapsTextStopAndUsage(t *testing.T) {
	response := httptest.NewRecorder()
	observation, err := forwardClaudeResponse(response, upstreamhttp.StreamingResponse{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: strings.NewReader(`{"id":"chatcmpl-1","model":"physical-secret","choices":[{"message":{"role":"assistant","content":"hello","tool_calls":null},"finish_reason":"length"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`),
	}, false, "logical/chat", time.Now)
	if err != nil || !observation.Completed || observation.InputTokens != 3 || observation.OutputTokens != 2 || !observation.UsageObserved {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	body := response.Body.String()
	for _, expected := range []string{`"type":"message"`, `"model":"logical/chat"`, `"type":"text"`, `"text":"hello"`, `"stop_reason":"max_tokens"`, `"input_tokens":3`, `"output_tokens":2`} {
		if !strings.Contains(body, expected) {
			t.Fatalf("response missing %s: %s", expected, body)
		}
	}
	if strings.Contains(body, "physical-secret") || strings.Contains(body, "chatcmpl-1") || !strings.Contains(body, `"id":"msg_`) {
		t.Fatalf("response leaked upstream identity: %s", body)
	}
}

func TestForwardClaudeSSEMapsNamedEventSequence(t *testing.T) {
	upstream := "data: {\"id\":\"chatcmpl-1\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	response := httptest.NewRecorder()
	observation, err := forwardClaudeSSE(response, strings.NewReader(upstream), "logical/chat", time.Now)
	if err != nil || !observation.Completed || observation.InputTokens != 4 || observation.OutputTokens != 2 || !observation.UsageObserved {
		t.Fatalf("observation=%+v err=%v body=%s", observation, err, response.Body.String())
	}
	body := response.Body.String()
	events := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	position := -1
	for _, event := range events {
		next := strings.Index(body[position+1:], "event: "+event)
		if next < 0 {
			t.Fatalf("missing event %s: %s", event, body)
		}
		position += next + 1
	}
	if strings.Contains(body, "physical-secret") || strings.Contains(body, "chatcmpl-1") || strings.Contains(body, "[DONE]") ||
		!strings.Contains(body, `"text":"hello","type":"text_delta"`) ||
		!strings.Contains(body, `"stop_reason":"end_turn"`) || !strings.Contains(body, `"output_tokens":2`) {
		t.Fatalf("translated stream = %s", body)
	}
}

func TestForwardClaudeSSEDoesNotAppendJSONAfterStartedFailure(t *testing.T) {
	before := httptest.NewRecorder()
	observation, err := forwardClaudeSSE(before, strings.NewReader("event: message\n\n"), "logical/chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || observation.Started || before.Body.Len() != 0 {
		t.Fatalf("before observation=%+v body=%q err=%v", observation, before.Body.String(), err)
	}

	after := httptest.NewRecorder()
	malformed := "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
		"data: {not-json}\n\n"
	observation, err = forwardClaudeSSE(after, strings.NewReader(malformed), "logical/chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || !observation.Started || strings.Contains(after.Body.String(), `"type":"error"`) {
		t.Fatalf("after observation=%+v body=%q err=%v", observation, after.Body.String(), err)
	}
}

func TestForwardClaudeRejectsUnsupportedChoicesAndMissingUsage(t *testing.T) {
	tests := []string{
		`{"id":"x","choices":[{"message":{"content":"x"},"finish_reason":"stop"}]}`,
		`{"id":"x","choices":[{"message":{"content":"x","tool_calls":[{"id":"secret"}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`{"id":"x","choices":[{"message":{"content":"x"},"finish_reason":"unknown"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	}
	for _, body := range tests {
		response := httptest.NewRecorder()
		_, err := forwardClaudeJSON(response, strings.NewReader(body), "logical/chat", time.Now)
		if !errors.Is(err, errInvalidUpstreamResponse) || response.Body.Len() != 0 {
			t.Fatalf("body=%s response=%q err=%v", body, response.Body.String(), err)
		}
	}
}
