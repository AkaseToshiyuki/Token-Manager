package inference

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

const desktopSearchTool = `{"name":"web_search","type":"web_search_20250305","max_uses":8}`
const searchCall = `{"index":0,"id":"tool_a","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"one & two\"}"}}`

func TestClaudeDesktopWebSearch(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.RequestURI() != "/search" || r.Method != "POST" || r.Header.Get("Authorization")+r.Header.Get("X-API-Key")+r.Header.Get("Cookie") != "" ||
			r.ParseForm() != nil || len(r.PostForm) != 2 || r.PostForm.Get("q") != "one & two" || r.PostForm.Get("format") != "json" {
			t.Error("unexpected search request or forwarded credentials")
		}
		io.WriteString(w, `{"results":[{"url":"javascript:bad"},{"url":"https://u:p@invalid.test"},{"url":"https://example.org/a","title":"A","content":"test-marker"}]}`)
	}))
	defer provider.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in chatRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Tools) != 1 || in.Tools[0].Function.Name != "web_search" {
			t.Error("incorrect tool translation")
		}
		if in.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, wire(`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[`+searchCall+`]},"finish_reason":"tool_calls"}]}`, toolUsage, "[DONE]"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"before","tool_calls":[`+searchCall+`]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
	}))
	defer up.Close()
	meter := &fakeMeter{}
	handler := func(port uint16) http.Handler {
		svc, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{Meter: meter, ClaudeWebSearchPort: port})
		if err != nil {
			t.Fatal(err)
		}
		return server.NewAnthropicHandler(fixtureAuth{}, nil, svc)
	}
	request := func(h http.Handler, tools string, stream bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/messages?beta=true", strings.NewReader(`{"model":"logical/chat","messages":[{"role":"user","content":"fixture"}],"max_tokens":32000,"stream":`+strconv.FormatBool(stream)+`,"tools":[`+tools+`],"tool_choice":{"type":"auto"},"output_config":{"effort":"medium"}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer fixture")
		r.Header.Set("anthropic-version", "2023-06-01")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request(handler(0), desktopSearchTool, true); w.Code != 400 || !strings.Contains(w.Body.String(), "web_search_unavailable") {
		t.Fatal("missing provider must fail before dispatch", w.Code, w.Body)
	}
	h := handler(uint16(provider.Listener.Addr().(*net.TCPAddr).Port))
	const ordinary = `{"type":"custom","name":"web_search","input_schema":{"type":"object"}}`
	for _, bad := range []string{desktopSearchTool + "," + ordinary, strings.Replace(desktopSearchTool, ":8", ":0", 1), strings.Replace(desktopSearchTool, ":8", `:8,"allowed_domains":["example.org"]`, 1)} {
		if w := request(h, bad, false); w.Code != 400 {
			t.Fatal("invalid server tool accepted", w.Code)
		}
	}
	for _, stream := range []bool{true, false} {
		w := request(h, desktopSearchTool, stream)
		b := w.Body.String()
		id := searchID("tool_a")
		for _, want := range []string{`"type":"server_tool_use"`, `"id":"` + id + `"`, `"tool_use_id":"` + id + `"`, `"type":"web_search_tool_result"`, `"type":"web_search_result"`, `"stop_reason":"end_turn"`, `"web_search_requests":1`, "test-marker", `"input_tokens":7`, `"output_tokens":2`} {
			if w.Code != 200 || !strings.Contains(b, want) || strings.Contains(b, "javascript:") || strings.Contains(b, "invalid.test") {
				t.Fatalf("missing %s or unsafe response %d %s", want, w.Code, b)
			}
		}
		if stream && (!strings.Contains(b, "event: message_stop") || strings.Count(b, "event: content_block_start") != 3 || strings.Count(b, "event: content_block_stop") != 3) {
			t.Fatal("incorrect search SSE", b)
		}
		if !stream && !json.Valid(w.Body.Bytes()) {
			t.Fatal("invalid JSON")
		}
		w = request(h, ordinary, stream)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"stop_reason":"tool_use"`) || strings.Contains(w.Body.String(), "server_tool_use") {
			t.Fatal("ordinary tool intercepted", w.Body)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("unexpected searches", calls.Load())
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if len(meter.finals) != 4 {
		t.Fatal("wrong number of metered requests", len(meter.finals))
	}
	for _, f := range meter.finals {
		if f.Usage == nil || f.Usage.InputTokens != 7 || f.Usage.OutputTokens != 2 {
			t.Fatal("search changed model metering")
		}
	}
}

func TestClaudeSearchProviderFailures(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, code string
	}{
		{429, "", "too_many_requests"}, {500, "", "unavailable"}, {302, "", "unavailable"}, {200, "{}", "unavailable"}, {200, strings.Repeat(" ", 1<<20) + `{"results":[]}`, "unavailable"}, {200, "timeout", "unavailable"},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/search" {
					t.Error("followed redirect")
				}
				if tc.body == "timeout" {
					io.Copy(io.Discard, r.Body)
					<-r.Context().Done()
					return
				}
				w.Header().Set("Location", "/wrong")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer provider.Close()
			s := newLocalSearch(uint16(provider.Listener.Addr().(*net.TCPAddr).Port))
			if tc.body == "timeout" {
				s.client.Timeout = 50 * time.Millisecond
			}
			result := s.run(t.Context(), "test")
			if result.text != "" || result.content.(map[string]string)["error_code"] != tc.code {
				t.Fatal("unexpected provider error")
			}
		})
	}
}

func TestClaudeSearchInvalidTool(t *testing.T) {
	c := claudeResponder{search: func(string) searchResult { t.Fatal("unexpected query"); return searchResult{} }}
	if result := c.executeSearch("web_search", json.RawMessage(`{"query":""}`)); result.content.(map[string]string)["error_code"] != "invalid_tool_input" || c.requests != 0 {
		t.Fatal("invalid input counted")
	}
	body := `{"id":"x","choices":[{"message":{"role":"assistant","content":"before","tool_calls":[` + searchCall + "," + strings.Replace(searchCall, "tool_a", "tool_b", 1) + `]},"finish_reason":"tool_calls"}]}`
	if _, err := c.forwardClaudeJSON(httptest.NewRecorder(), strings.NewReader(body), "chat", time.Now); err == nil {
		t.Fatal("multiple calls accepted")
	}
}

func TestClaudeSearchStreamProviderError(t *testing.T) {
	c := claudeResponder{search: func(string) searchResult { return searchError("unavailable") }}
	stream := wire(
		`{"id":"stream","choices":[{"index":0,"delta":{"role":"assistant","content":"before"}}]}`,
		`{"id":"stream","choices":[{"index":0,"delta":{"tool_calls":[`+searchCall+`]},"finish_reason":"tool_calls"}]}`,
		toolUsage, "[DONE]")
	w := httptest.NewRecorder()
	if _, err := c.forwardClaudeSSE(w, strings.NewReader(stream), "chat", time.Now); err != nil {
		t.Fatal(err)
	}
	b := w.Body.String()
	for _, want := range []string{`"type":"web_search_tool_result_error"`, `"error_code":"unavailable"`, `"web_search_requests":1`, `"stop_reason":"end_turn"`, "event: message_stop"} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %s in SSE", want)
		}
	}
	if strings.Count(b, "event: content_block_start") != 3 || strings.Count(b, "event: content_block_stop") != 3 {
		t.Fatal("incorrect error block sequence")
	}
}
