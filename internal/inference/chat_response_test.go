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

func TestForwardChatJSONRewritesModelAndCollectsUsage(t *testing.T) {
	response := httptest.NewRecorder()
	observation, err := forwardChatResponse(response, upstreamhttp.StreamingResponse{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       strings.NewReader(`{"id":"chatcmpl-1","model":"physical-secret","choices":[{"index":0,"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`),
	}, false, true, "logical/chat", time.Now)
	if err != nil || !observation.Started || !observation.Completed || observation.InputTokens != 3 ||
		observation.OutputTokens != 2 || !observation.UsageObserved {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"model":"logical/chat"`) ||
		strings.Contains(response.Body.String(), "physical-secret") || !strings.Contains(response.Body.String(), `"content":"hello"`) {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
}

func TestForwardChatSSERewritesEveryChunkAndRequiresDone(t *testing.T) {
	response := httptest.NewRecorder()
	body := "data: {\"id\":\"x\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"model\":\"physical-secret\",\"choices\":[],\"usage\":{\"completion_tokens\":4}}\n\n" +
		"data: [DONE]\n\n"
	observation, err := forwardChatSSE(response, strings.NewReader(body), true, "logical/chat", time.Now)
	if err != nil || !observation.Completed || observation.OutputTokens != 4 || observation.UsageObserved {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	if strings.Count(response.Body.String(), `"model":"logical/chat"`) != 2 ||
		strings.Contains(response.Body.String(), "physical-secret") || !strings.HasSuffix(response.Body.String(), "data: [DONE]\n\n") {
		t.Fatalf("SSE response = %q", response.Body.String())
	}

	before := httptest.NewRecorder()
	observation, err = forwardChatSSE(before, strings.NewReader("event: message\n\n"), true, "logical/chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || observation.Started || before.Body.Len() != 0 {
		t.Fatalf("pre-stream malformed observation=%+v body=%q err=%v", observation, before.Body.String(), err)
	}

	after := httptest.NewRecorder()
	malformed := "data: {\"model\":\"p\",\"choices\":[]}\n\nevent: secret\n\n"
	observation, err = forwardChatSSE(after, strings.NewReader(malformed), true, "logical/chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || !observation.Started || strings.Contains(after.Body.String(), "secret") {
		t.Fatalf("post-stream malformed observation=%+v body=%q err=%v", observation, after.Body.String(), err)
	}
}

func TestForwardChatResponseRejectsUpstreamFailuresWithoutForwardingBody(t *testing.T) {
	tests := []struct {
		status int
		want   error
	}{
		{http.StatusTooManyRequests, errUpstreamOverloaded},
		{http.StatusBadRequest, errUpstreamRejected},
		{http.StatusInternalServerError, errUpstreamFailed},
	}
	for _, test := range tests {
		response := httptest.NewRecorder()
		_, err := forwardChatResponse(response, upstreamhttp.StreamingResponse{
			StatusCode: test.status, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: strings.NewReader(`{"error":"upstream-secret"}`),
		}, false, true, "logical/chat", time.Now)
		if !errors.Is(err, test.want) || response.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q err=%v", test.status, response.Body.String(), err)
		}
	}
}

func TestForwardChatSSEMetersInternalUsageWithoutExposingIt(t *testing.T) {
	response := httptest.NewRecorder()
	body := "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n" +
		"data: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}\n\n" +
		"data: [DONE]\n\n"
	observation, err := forwardChatSSE(response, strings.NewReader(body), false, "logical/chat", time.Now)
	if err != nil || !observation.Completed || observation.InputTokens != 5 || observation.OutputTokens != 1 || !observation.UsageObserved {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	if strings.Contains(response.Body.String(), `"usage"`) || strings.Count(response.Body.String(), `"model":"logical/chat"`) != 1 {
		t.Fatalf("internal usage leaked to caller: %q", response.Body.String())
	}
}
