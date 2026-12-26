package inference

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

func TestResponsesRejectsUntranslatableRequests(t *testing.T) {
	for _, fields := range []string{
		`"store":true`, `"previous_response_id":"resp_x"`, `"conversation":"x"`, `"background":true`,
		`"tools":[{"type":"web_search"}]`, `"tools":[{"type":"namespace","name":"n","tools":[]}]`,
		`"reasoning":{"effort":"invalid"}`, `"text":{"format":{"type":"json_schema"}}`, `"include":["unrecognized"]`,
		`"tool_choice":"required"`, `"store":false,"store":true`,
	} {
		if _, _, e := translateResponses([]byte(`{"model":"m","input":"text",` + fields + "}")); e == nil {
			t.Fatalf("accepted %s", fields)
		}
	}
	for _, input := range []string{
		`[{"type":"item_reference","id":"other"}]`, `[{"type":"reasoning","encrypted_content":"opaque"}]`,
		`[{"role":"user","content":[{"type":"input_image","image_url":"https://invalid.test"}]}]`,
		`[{"type":"function_call_output","call_id":"missing","output":"x"}]`,
		`[{"type":"function_call","name":"f","call_id":"x","arguments":"{}"}]`,
		`[{"role":"user","content":"x","secret":true}]`,
		`[` + strings.Repeat(`{"role":"user","content":"x"},`, maximumMessages) + `{"role":"user","content":"x"}]`,
	} {
		if _, _, e := translateResponses([]byte(`{"model":"m","input":` + input + "}")); e == nil {
			t.Fatal("accepted unsupported history or over-limit list")
		}
	}
}

func TestResponsesParallelHistoryAndUsage(t *testing.T) {
	const argsA = `{"n":3}`
	body := `{"model":"logical/chat","instructions":"synthetic","input":[{"role":"user","content":"x"},{"type":"function_call","name":"f","call_id":"a","arguments":"{\"n\":3}"},{"type":"function_call","name":"f","call_id":"b","arguments":"{}"},{"type":"function_call_output","call_id":"b","output":"B"},{"type":"function_call_output","call_id":"a","output":"A"}],"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}],"parallel_tool_calls":true,"store":false,"client_metadata":{"private":"caller-only"},"prompt_cache_key":"caller-only"}`
	c, stream, e := translateResponses([]byte(body))
	if e != nil || stream || len(c.Messages) != 5 || len(c.Messages[2].ToolCalls) != 2 || c.Messages[2].ToolCalls[0].Function.Arguments != argsA || c.Messages[3].ToolCallID != "b" || c.Messages[4].ToolCallID != "a" {
		t.Fatalf("history translation failed: %v", e)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Contains(raw, []byte("caller-only")) || r.Header.Get("X-Client-Metadata") != "" || r.URL.Path != "/v1/chat/completions" {
			t.Error("metadata leaked or wrong route")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire(`{"id":"secret_model_uri","choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"f","arguments":"{\"n\":"}},{"index":1,"id":"b","type":"function","function":{"name":"f","arguments":"{"}}]}}]}`,
			`{"id":"secret_model_uri","choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"}"}},{"index":0,"function":{"arguments":"3}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"secret_model_uri","choices":[],"usage":{"prompt_tokens":32,"completion_tokens":5}}`, "[DONE]"))
	}))
	defer up.Close()
	met := &fakeMeter{}
	s, e := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{Meter: met})
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Client-Metadata", "caller-only")
	req.Header.Set("Authorization", "Bearer fixture")
	server.NewOpenAIHandler(fixtureAuth{}, nil, s).ServeHTTP(w, req)
	var out struct {
		Model, Status string
		Output        []struct {
			CallID    string `json:"call_id"`
			Arguments string
		}
		Usage struct {
			Total int `json:"total_tokens"`
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Model != "logical/chat" || out.Status != "completed" || out.Usage.Total != 37 || strings.Contains(w.Body.String(), "secret_model_uri") || len(out.Output) != 2 || out.Output[0].Arguments != argsA || out.Output[1].Arguments != "{}" || out.Output[0].CallID != "a" || out.Output[1].CallID != "b" {
		t.Fatalf("bad mapped result: %s", w.Body)
	}
	if len(met.requests) != 1 || met.requests[0].Endpoint != metering.EndpointResponses || len(met.attempts) != 1 || len(met.finals) != 1 || met.finals[0].Usage == nil || met.finals[0].Usage.OutputTokens != 5 || met.finals[0].Status != metering.StatusSucceeded {
		t.Fatalf("wrong metering: %+v", met.finals)
	}
}

func TestResponsesRejectsIncompleteOrUnsupportedStream(t *testing.T) {
	const good = `{"id":"x","choices":[{"delta":{"content":"visible"},"finish_reason":"stop"}]}`
	const open = `{"id":"x","choices":[{"delta":{"content":"visible"}}]}`
	for _, data := range []string{wire(good), wire(open, "[DONE]"), wire(open, `{"id":"x","choices":[{"delta":{"reasoning_content":"secret"}}]}`, "[DONE]"), wire(open, `{"id":"x","choices":[{"delta":{"tool_calls":[{"index":0,"id":"t","type":"function","function":{"name":"unoffered","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"), wire(open, `{"id":"x","choices":[],"usage":{"prompt_tokens":-3,"completion_tokens":2}}`, "[DONE]")} {
		w := httptest.NewRecorder()
		obs, e := forwardResponses(w, upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: strings.NewReader(data)}, "logical", true, chatRequest{}, time.Now)
		if !errors.Is(e, errInvalidUpstreamResponse) || obs.Completed || obs.UsageObserved || !strings.Contains(w.Body.String(), "response.failed") || strings.Contains(w.Body.String(), "response.completed") || strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("bad termination: %+v %v", obs, e)
		}
	}
}

// "error": null 是包装器的成功形态，不得判流无效。
func TestResponsesAcceptsNullErrorField(t *testing.T) {
	data := wire(`{"id":"x","error":null,"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`, "[DONE]")
	w := httptest.NewRecorder()
	obs, e := forwardResponses(w, upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: strings.NewReader(data)}, "logical", true, chatRequest{}, time.Now)
	if e != nil || !obs.Completed {
		t.Fatalf("obs=%+v err=%v body=%s", obs, e, w.Body.String())
	}
}

func TestResponsesAuthAndCancellation(t *testing.T) {
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, wire(`{"id":"x","choices":[{"index":0,"delta":{"content":"first"}}]}`))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
	}))
	defer up.Close()
	s, e := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if e != nil {
		t.Fatal(e)
	}
	gw := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, nil, s))
	defer gw.Close()
	noAuth, e := http.Post(gw.URL+"/v1/responses", "application/json", strings.NewReader("bad"))
	if e != nil {
		t.Fatal(e)
	}
	noAuth.Body.Close()
	if noAuth.StatusCode != 401 {
		t.Fatalf("unauthenticated status %d", noAuth.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/responses", strings.NewReader(`{"model":"logical/chat","input":"x","stream":true}`))
	r.Header.Set("Authorization", "Bearer fixture")
	r.Header.Set("Content-Type", "application/json")
	out, e := http.DefaultClient.Do(r)
	if e != nil {
		t.Fatal(e)
	}
	defer out.Body.Close()
	scan := bufio.NewScanner(out.Body)
	seen := false
	for scan.Scan() {
		if strings.HasPrefix(scan.Text(), "event: response.output_text.delta") {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("no flushed delta before upstream finished")
	}
	cancel()
	out.Body.Close()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream not canceled")
	}
}

func TestResponsesRejectsDeniedGrantThroughSharedDispatch(t *testing.T) {
	cat := inferenceCatalogForURL("http://127.0.0.1:1")
	cat.dispatchErr = catalog.ErrLogicalModelNotFound
	s, e := NewService(cat, scheduler.NewBroker(), Options{})
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"m","input":"x"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeResponses(w, r, apikey.Principal{})
	if w.Code != 404 || cat.callback != 0 {
		t.Fatalf("denied model status=%d, callbacks=%d", w.Code, cat.callback)
	}
}

func TestResponsesQuotaBeforeDispatch(t *testing.T) {
	cat := inferenceCatalogForURL("http://127.0.0.1:1")
	met := &fakeMeter{}
	usage := &staticQuotaUsage{tokens: 100}
	s, e := NewService(cat, scheduler.NewBroker(), Options{Limiter: quotaLimiterWithUsage(usage), Meter: met})
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"logical/chat","input":"x"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	limit := int64(100)
	s.ServeResponses(w, r, apikey.Principal{APIKeyID: "key", ModelGrants: []string{"logical-1"}, Limits: apikey.Limits{TokensPerMinute: &limit}})
	if w.Code != 429 || len(met.requests) != 0 || cat.callback != 0 || s.broker.QueueSnapshot().Waiting != 0 {
		t.Fatalf("quota gate status=%d attempts=%d", w.Code, cat.callback)
	}
}

func TestResponsesTruncatedToolIsIncomplete(t *testing.T) {
	const chunk = `{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","id":"a","function":{"name":"f","arguments":"{"}}]},"finish_reason":"length"}]}`
	for _, stream := range []bool{false, true} {
		c, _, err := translateResponses([]byte(`{"model":"m","input":"x","tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		u := upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: strings.NewReader(wire(chunk, "[DONE]"))}
		o, err := forwardResponses(w, u, "m", stream, c, time.Now)
		body := w.Body.String()
		if err != nil || !o.Completed || !strings.Contains(body, `"reason":"max_output_tokens"`) || !strings.Contains(body, `"arguments":"{"`) || strings.Contains(body, "response.function_call_arguments.done") || strings.Contains(body, `"status":"completed"`) {
			t.Fatalf("truncated tool stream=%t: %v %s", stream, err, body)
		}
	}
}

func TestResponsesCodexTools(t *testing.T) {
	const fn = `{"type":"function","name":"read","parameters":{"type":"object"}}`
	const ns = `{"type":"namespace","name":"repo","tools":[` + fn + `]}`
	const patch = `{"type":"custom","name":"apply_patch","format":{"type":"grammar","syntax":"lark","definition":"fixture"}}`
	const tools = `"tools":[` + fn + `,` + ns + `,` + patch + `]`
	const choice = `"tool_choice":{"type":"function","namespace":"repo","name":"read"}`
	const body = `{"model":"m","input":"x",` + tools + `,` + choice + `}`
	c, _, err := translateResponses([]byte(body))
	if err != nil || len(c.Tools) != 3 || c.Tools[0].Function.Name != "read" || c.Tools[1].Function.Name != "ns4_repo_read" || !strings.Contains(string(c.ToolChoice), "ns4_repo_read") {
		t.Fatalf("tool mapping: %v", err)
	}
	for _, bad := range []string{strings.Replace(body, fn, `{"type":"function","name":"ns4_repo_read","parameters":{"type":"object"}}`, 1), strings.Replace(body, "repo", "other", 1), strings.Replace(body, "apply_patch", "other", 1)} {
		if _, _, err := translateResponses([]byte(bad)); err == nil {
			t.Fatal("accepted invalid or ambiguous tool")
		}
	}
	c.ToolChoice = nil
	tests := []struct{ name, args, want string }{
		{"ns4_repo_read", "{}", `"namespace":"repo"`},
		{"apply_patch", `{"input":"*** Begin Patch\n*** Add File: a\n+x\n*** End Patch"}`, `"type":"custom_tool_call"`},
		{"apply_patch", `{"input":"broken"}`, ""},
	}
	for _, tt := range tests {
		arg, _ := json.Marshal(tt.args)
		data := wire(fmt.Sprintf(`{"id":"t","choices":[{"delta":{"tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":%q,"arguments":%s}}]},"finish_reason":"tool_calls"}]}`, tt.name, arg), "[DONE]")
		w := httptest.NewRecorder()
		_, err := forwardResponses(w, upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: strings.NewReader(data)}, "m", true, c, time.Now)
		out := w.Body.String()
		if tt.want == "" {
			if err == nil || strings.Contains(out, "response.custom_tool_call_input.") {
				t.Fatal("malformed patch emitted")
			}
			continue
		}
		if err != nil || !strings.Contains(out, tt.want) || !strings.Contains(out, `"call_id":"c"`) || strings.Contains(out, "ns4_repo_read") {
			t.Fatalf("invalid tool event: %v", err)
		}
		if tt.name == "apply_patch" && (!strings.Contains(out, "response.custom_tool_call_input.delta") || !strings.Contains(out, "response.custom_tool_call_input.done") || strings.Contains(out, "response.function_call_arguments.")) {
			t.Fatal("wrong patch events")
		}
	}
	const replay = `{"model":"m",` + tools + `,"input":[{"role":"user","content":"x"},{"type":"function_call","namespace":"repo","name":"read","call_id":"x","arguments":"{}"},{"type":"function_call_output","call_id":"x","output":"a"},{"type":"custom_tool_call","name":"apply_patch","call_id":"y","input":"*** Begin Patch\n*** End Patch"},{"type":"custom_tool_call_output","call_id":"y","output":"ok"}]}`
	r, _, err := translateResponses([]byte(replay))
	if err != nil || len(r.Messages) != 5 || r.Messages[1].ToolCalls[0].Function.Name != "ns4_repo_read" || r.Messages[4].ToolCallID != "y" {
		t.Fatalf("tool replay: %v", err)
	}
	if _, _, err := translateResponses([]byte(strings.Replace(replay, "custom_tool_call_output", "function_call_output", 1))); err == nil {
		t.Fatal("accepted mismatched output")
	}
}

func TestResponsesTruncatedPatchIsIncomplete(t *testing.T) {
	c, _, err := translateResponses([]byte(`{"model":"m","input":"x","tools":[{"type":"custom","name":"apply_patch","format":{"type":"grammar","syntax":"lark","definition":"fixture"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []bool{false, true} {
		for _, input := range []string{`{"input":"*** Begin Patch`, `{"input":"*** Begin Patch\n*** End Patch"}`} {
			arg, _ := json.Marshal(input)
			data := wire(fmt.Sprintf(`{"id":"x","choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"apply_patch","arguments":%s}}]},"finish_reason":"length"}]}`, arg), "[DONE]")
			w := httptest.NewRecorder()
			u := upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: strings.NewReader(data)}
			obs, err := forwardResponses(w, u, "m", stream, c, time.Now)
			out := w.Body.String()
			if err != nil || !obs.Completed || strings.Contains(out, "Begin Patch") || strings.Contains(out, "response.custom_tool_call_input.") || strings.Contains(out, "response.failed") {
				t.Fatalf("stream=%t invalid truncated patch output: %v", stream, err)
			}
			var result struct {
				Status  string
				Details struct{ Reason string } `json:"incomplete_details"`
				Output  []struct {
					Status, Type string
					CallID       string `json:"call_id"`
					Input        *string
				}
			}
			if stream {
				readUsageEvent(t, out, "response.incomplete", &struct{ Response any }{&result})
			} else if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Status != "incomplete" || result.Details.Reason != "max_output_tokens" || len(result.Output) != 1 || result.Output[0].Type != "custom_tool_call" || result.Output[0].Status != "incomplete" || result.Output[0].CallID != "a" || result.Output[0].Input == nil || *result.Output[0].Input != "" {
				t.Fatalf("stream=%t missing incomplete tool or unsafe input", stream)
			}
		}
	}
}
