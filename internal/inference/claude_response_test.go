package inference

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

func TestForwardClaudeJSONMapsTextStopAndUsage(t *testing.T) {
	response := httptest.NewRecorder()
	observation, err := claudeResponder{}.forwardClaudeResponse(response, upstreamhttp.StreamingResponse{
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

func TestForwardClaudeJSONAcceptsNullContentFromReasoningTarget(t *testing.T) {
	// 推理后端把预算耗在推理通道时返回 content: null（finish_reason "length"）。
	// 这是有效的空消息，必须返回 200 + 空 content 数组，而不是 502 upstream_error。
	response := httptest.NewRecorder()
	observation, err := claudeResponder{}.forwardClaudeResponse(response, upstreamhttp.StreamingResponse{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: strings.NewReader(`{"id":"chatcmpl-2","model":"physical-secret","choices":[{"message":{"role":"assistant","content":null,"tool_calls":null},"finish_reason":"length"}],"usage":{"prompt_tokens":17,"completion_tokens":32,"total_tokens":49}}`),
	}, false, "logical/chat", time.Now)
	if err != nil || !observation.Completed || observation.InputTokens != 17 || observation.OutputTokens != 32 {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	body := response.Body.String()
	for _, expected := range []string{`"type":"message"`, `"content":[]`, `"stop_reason":"max_tokens"`, `"output_tokens":32`} {
		if !strings.Contains(body, expected) {
			t.Fatalf("response missing %s: %s", expected, body)
		}
	}
}

func TestForwardClaudeSSEMapsNamedEventSequence(t *testing.T) {
	upstream := "data: {\"id\":\"chatcmpl-1\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"model\":\"physical-secret\",\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"id\":\"chatcmpl-1\",\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	response := httptest.NewRecorder()
	observation, err := claudeResponder{}.forwardClaudeSSE(response, strings.NewReader(upstream), "logical/chat", time.Now)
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
	// Independent consumer semantics: the official SDK overwrites cumulative
	// usage fields in message_delta instead of adding them to message_start.
	var clientInput, clientOutput int64
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event struct {
			Type    string `json:"type"`
			Message struct {
				Usage map[string]int64 `json:"usage"`
			} `json:"message"`
			Usage map[string]int64 `json:"usage"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "message_start" {
			clientInput, clientOutput = event.Message.Usage["input_tokens"], event.Message.Usage["output_tokens"]
		}
		if event.Type == "message_delta" {
			if value, present := event.Usage["input_tokens"]; present {
				clientInput = value
			}
			clientOutput = event.Usage["output_tokens"]
		}
	}
	if clientInput != 4 || clientOutput != 2 {
		t.Fatalf("client final usage=%d/%d, want synthetic upstream 4/2", clientInput, clientOutput)
	}
	if os.Getenv("TOKENMANAGER_ANTHROPIC_SDK_MODULE") != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "scripts", "claude_sdk_smoke.mjs"))
		command.Stdin = strings.NewReader(body)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("official SDK smoke: %v %s", err, output)
		}
		var usage struct {
			Input  int64 `json:"input_tokens"`
			Output int64 `json:"output_tokens"`
		}
		if err := json.Unmarshal(output, &usage); err != nil || usage.Input != 4 || usage.Output != 2 {
			t.Fatalf("official SDK usage=%s err=%v", output, err)
		}
	}
	if strings.Contains(body, "physical-secret") || strings.Contains(body, "chatcmpl-1") || strings.Contains(body, "[DONE]") ||
		!strings.Contains(body, `"text":"hello","type":"text_delta"`) ||
		!strings.Contains(body, `"stop_reason":"end_turn"`) || !strings.Contains(body, `"output_tokens":2`) {
		t.Fatalf("translated stream = %s", body)
	}
}

// 部分网关包装器（OneAPI/new-api 等）在成功响应里携带 "error": null，
// 那不是错误帧，不得整体判 502。
func TestForwardClaudeJSONAcceptsNullErrorField(t *testing.T) {
	response := httptest.NewRecorder()
	observation, err := claudeResponder{}.forwardClaudeJSON(response,
		strings.NewReader(`{"id":"x","error":null,"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`),
		"logical/chat", time.Now)
	if err != nil || !observation.Started || !observation.UsageObserved {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	if !strings.Contains(response.Body.String(), `"text":"ok"`) {
		t.Fatalf("response = %s", response.Body.String())
	}
}

// 流式路径同样不得把 "error": null 当错误帧；message_start 即首帧，
// 推理-only 流的 TTFT 不得缺测。
func TestForwardClaudeSSEAcceptsNullErrorFieldAndTimesFirstFrame(t *testing.T) {
	response := httptest.NewRecorder()
	body := "data: {\"id\":\"x\",\"error\":null,\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1}}\n\n" +
		"data: [DONE]\n\n"
	observation, err := claudeResponder{}.forwardClaudeSSE(response, strings.NewReader(body), "logical/chat", time.Now)
	if err != nil || !observation.Completed || observation.FirstTokenAt.IsZero() {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	if !strings.Contains(response.Body.String(), "message_start") || !strings.Contains(response.Body.String(), `"text":"hi"`) {
		t.Fatalf("stream = %s", response.Body.String())
	}
}

func TestForwardClaudeSSEDoesNotAppendJSONAfterStartedFailure(t *testing.T) {
	before := httptest.NewRecorder()
	observation, err := claudeResponder{}.forwardClaudeSSE(before, strings.NewReader("event: message\n\n"), "logical/chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || observation.Started || before.Body.Len() != 0 {
		t.Fatalf("before observation=%+v body=%q err=%v", observation, before.Body.String(), err)
	}

	after := httptest.NewRecorder()
	malformed := "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
		"data: {not-json}\n\n"
	observation, err = claudeResponder{}.forwardClaudeSSE(after, strings.NewReader(malformed), "logical/chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || !observation.Started || strings.Contains(after.Body.String(), `"type":"error"`) {
		t.Fatalf("after observation=%+v body=%q err=%v", observation, after.Body.String(), err)
	}
}

func TestForwardClaudeRejectsUnsupportedChoices(t *testing.T) {
	tests := []string{
		`{"id":"x","choices":[{"message":{"content":{"unexpected":"shape"}},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`{"id":"x","choices":[{"message":{"content":"x","tool_calls":[{"id":"secret"}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`{"id":"x","choices":[{"message":{"content":"x"},"finish_reason":"unknown"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	}
	for _, body := range tests {
		response := httptest.NewRecorder()
		_, err := claudeResponder{}.forwardClaudeJSON(response, strings.NewReader(body), "logical/chat", time.Now)
		if !errors.Is(err, errInvalidUpstreamResponse) || response.Body.Len() != 0 {
			t.Fatalf("body=%s response=%q err=%v", body, response.Body.String(), err)
		}
	}
}

// 与流式路径及 chat 协议对齐：usage 缺失不再整体拒绝，照常出帧但不记账。
func TestForwardClaudeJSONToleratesMissingUsage(t *testing.T) {
	response := httptest.NewRecorder()
	observation, err := claudeResponder{}.forwardClaudeJSON(response,
		strings.NewReader(`{"id":"x","choices":[{"message":{"content":"x"},"finish_reason":"stop"}]}`),
		"logical/chat", time.Now)
	if err != nil || !observation.Started || observation.UsageObserved ||
		observation.InputTokens != 0 || observation.OutputTokens != 0 {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
	if !strings.Contains(response.Body.String(), `"usage":{"input_tokens":0,"output_tokens":0}`) {
		t.Fatalf("usage frame = %s", response.Body.String())
	}
}
