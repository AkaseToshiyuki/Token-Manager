package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	if strings.Count(response.Body.String(), `"model":"logical/chat"`) != 1 ||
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

// 部分网关包装器在成功响应里携带 "error": null——不是错误帧。
func TestForwardChatResponseAcceptsNullErrorField(t *testing.T) {
	response := httptest.NewRecorder()
	observation, err := forwardChatResponse(response, upstreamhttp.StreamingResponse{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body: strings.NewReader(`{"id":"x","error":null,"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4},"model":"physical"}`),
	}, false, true, "logical/chat", time.Now)
	if err != nil || !observation.Started || response.Body.Len() == 0 {
		t.Fatalf("observation=%+v err=%v body=%s", observation, err, response.Body.String())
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

func TestResponseChoicesWireCompatibility(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":2,"completion_tokens":3}`
	for _, tt := range []struct {
		name    string
		choices string // JSON object member, including trailing comma, or absent
		encoded string // expected compact member in the response
		empty   bool
		invalid bool
	}{
		{name: "absent"},
		{name: "null", choices: `"choices": null,`, encoded: `"choices":null,`, empty: true},
		{name: "array of whitespace", choices: "\"choices\": \n [ \r\t ] ,", encoded: `"choices":[],`, empty: true},
		{name: "null element", choices: `"choices":[ null ],`, encoded: `"choices":[null],`},
		{name: "opaque elements", choices: `"choices":[ {"x":9007199254740993}, "]", [] ],`,
			encoded: `"choices":[{"x":9007199254740993},"]",[]],`},
		{name: "wrong type", choices: `"choices":{},`, invalid: true},
		{name: "string resembling array", choices: `"choices":"[]",`, invalid: true},
		{name: "number", choices: `"choices":1,`, invalid: true},
		{name: "false", choices: `"choices":false,`, invalid: true},
		{name: "bad element", choices: `"choices":[0,],`, invalid: true},
		{name: "duplicate nested key", choices: `"choices":[{"x":1,"\u0078":2}],`, invalid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte("{" + tt.choices + usage + "}")
			for _, tc := range []struct{ requireChoices, exposeUsage bool }{
				{true, true}, {false, true}, {false, false},
			} {
				data, in, out, _, seen, skip, err := rewriteResponseDocument(raw, []byte(`"logical"`), tc.requireChoices, tc.exposeUsage, nil)
				if tt.invalid || (tc.requireChoices && tt.choices == "") {
					if !errors.Is(err, errInvalidUpstreamResponse) || len(data) != 0 {
						t.Fatalf("mode=%+v: expected rejection, got %q, %v", tc, data, err)
					}
					continue
				}
				want := "{" + tt.encoded + `"model":"logical"`
				if tc.exposeUsage {
					want += "," + usage
				}
				want += "}"
				if err != nil || string(data) != want || in != 2 || out != 3 || !seen || skip != (tt.empty && !tc.exposeUsage) {
					t.Fatalf("mode=%+v: data=%q in=%d out=%d seen=%t skip=%t err=%v", tc, data, in, out, seen, skip, err)
				}
			}
		})
	}
}

func FuzzChatDeltaRewrite(f *testing.F) {
	for _, frame := range []string{
		`{"model":"old","choices":[{"delta":{"content":"text"}}]}`,
		`{"a":[[],{}],"choices":[{"delta":{"refusal":"declined"}}],"model":"p\"h"}`,
		`{"choices":[{"delta":{"function_call":{"arguments":"{"}}}],"model":"old"}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"read"}}]}}],"model":"old"}`,
		`{"choices":[{"delta":{"role":"assistant"}}],"model":"old","usage":null}`,
		`{"model":"one","\u006dodel":"two","choices":[]}`,
		`{"model":"old","choices":[],"error":{}}`,
		"{\n\"model\":\"old\",\"choices\":[]}",
	} {
		f.Add(frame, true)
		f.Add(frame, false)
	}
	f.Fuzz(func(t *testing.T, frame string, expose bool) {
		if len(frame) > 8192 {
			t.Skip()
		}
		model := json.RawMessage(`"logical/model"`)
		var content bool
		got, i, o, _, seen, skip, err := rewriteResponseDocument([]byte(frame), model, false, expose, &content)
		ref, ri, ro, _, rs, rskip, re := rewriteResponseDocument([]byte(frame), model, false, expose, nil)
		if !errors.Is(err, re) || i != ri || o != ro || seen != rs || skip != rskip {
			t.Fatal("different observations")
		}
		if err != nil {
			return
		}
		decode := func(buf []byte) any {
			d := json.NewDecoder(bytes.NewReader(buf))
			d.UseNumber()
			var v any
			if err := d.Decode(&v); err != nil {
				t.Fatal(err)
			}
			return v
		}
		if !reflect.DeepEqual(decode(got), decode(ref)) || bytes.ContainsAny(got, "\r\n") {
			t.Fatal("different wire result")
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(frame), &doc); err != nil {
			t.Fatal(err)
		}
		if content != contentInChoices(doc["choices"]) {
			t.Fatal("different content observation")
		}
	})
}

func TestMixedReasoningDetailsDoNotHideDeliveredOutput(t *testing.T) {
	for _, frame := range []string{
		`[{"delta":{"reasoning_details":{},"content":"x"}}]`,
		`[{"delta":{"reasoning_details":[false,{"text":"x"}]}}]`,
		`[{"delta":{"reasoning_details":"opaque","tool_calls":[{"function":{"arguments":"{}"}}]}}]`,
	} {
		if !contentInChoices([]byte(frame)) {
			t.Errorf("ignored recognized output in %s", frame)
		}
	}
}

func TestUpstreamParameterErrorsAreSafeAndNonRetryable(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, code string
		want       int
	}{
		{400, `{"error":{"code":"context_length_exceeded","message":"private sample"}}`, "context_length_exceeded", 400},
		{400, `{"error":{"message":"At most 1 video(s) may be provided; private sample"}}`, "video_limit_exceeded", 400},
		{422, `{"error":{"param":"max_tokens","message":"private sample"}}`, "invalid_output_token_limit", 400},
		{422, `{"detail":[{"loc":["body","messages",0],"type":"value_error","input":"private sample"}]}`, "invalid_request_parameter", 400},
		{413, "private sample", "request_too_large", 413},
		{401, `{"error":{"code":"context_length_exceeded","message":"private sample"}}`, "upstream_rejected_request", 502},
		{400, `{"error":{"message":"private sample"}}`, "upstream_rejected_request", 502},
	} {
		svc := Service{}
		res := httptest.NewRecorder()
		err := classifyInputRejection(upstreamhttp.StreamingResponse{StatusCode: tc.status, Body: strings.NewReader(tc.body)})
		svc.writeProxyError(res, httptest.NewRequest("POST", "/", nil), err, func(w http.ResponseWriter, _ *http.Request, status int, code, msg string) {
			writeChatError(w, status, code, msg)
		})
		if res.Code != tc.want || !strings.Contains(res.Body.String(), tc.code) || strings.Contains(res.Body.String(), "private sample") || meteringErrorCode(err, false) != tc.code {
			t.Fatalf("unexpected error %d %s", res.Code, res.Body)
		}
	}
}
