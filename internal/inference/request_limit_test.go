package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

func TestInferenceRequestLimitsBeforeDispatch(t *testing.T) {
	cat := inferenceCatalogForURL("http://127.0.0.1:1")
	service, err := NewService(cat, scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []struct {
		path, body string
		serve      func(http.ResponseWriter, *http.Request, apikey.Principal)
	}{
		{"/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"x"}]}`, service.ServeChat},
		{"/v1/messages", `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"x"}]}`, service.ServeMessage},
		{"/v1/responses", `{"model":"m","input":"x"}`, service.ServeResponses},
	} {
		t.Run(protocol.path, func(t *testing.T) {
			for _, kind := range []string{"declared", "unknown-length", "invalid"} {
				body := protocol.body
				if kind == "unknown-length" {
					body += strings.Repeat(" ", maximumRequestBytes+1-len(body))
				}
				if kind == "invalid" {
					body = "{"
				}
				reader := strings.NewReader(body)
				req := httptest.NewRequest("POST", protocol.path, reader)
				req.Header.Set("Content-Type", "application/json")
				if kind == "unknown-length" {
					req.ContentLength = -1
				}
				if kind == "declared" {
					req.ContentLength = maximumRequestBytes + 1
				}
				w := httptest.NewRecorder()
				protocol.serve(w, req, apikey.Principal{})
				status, code := 413, "request_too_large"
				if kind == "invalid" {
					status, code = 400, "validation_failed"
				}
				if kind == "declared" && reader.Len() != len(body) {
					t.Fatal("read body with oversized Content-Length")
				}
				var result struct{ Error struct{ Code, Type string } }
				if w.Code != status || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Error.Code != code || result.Error.Type != "invalid_request_error" || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), protocol.body) {
					t.Fatalf("%s status=%d code=%s type=%s", kind, w.Code, result.Error.Code, result.Error.Type)
				}
			}
		})
	}
	if cat.callback != 0 {
		t.Fatal("dispatched rejected request")
	}
}

func TestUnknownLengthInferenceBodyIsBounded(t *testing.T) {
	reader := strings.NewReader(strings.Repeat(" ", maximumRequestBytes+2))
	r := httptest.NewRequest("POST", "/", io.NopCloser(reader))
	r.Header.Set("Content-Type", "application/json")
	var size *requestSizeError
	if raw, err := readInferenceBody(r); !errors.As(err, &size) || raw != nil || reader.Len() != 1 {
		t.Fatalf("unbounded read: remaining=%d, error=%v", reader.Len(), err)
	}
}

func TestDSHLongXMLToolHistory(t *testing.T) {
	const prefix = `{"model":"DeepSeek-Flash","stream":true,"max_tokens":65536,"messages":[{"role":"user","content":"x"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"`
	const suffix = `"}]}`
	const model = "DeepSeek-V4.1-Flash-1214"
	for _, n := range []int{967204, 1048570, 1048577, 16 << 20} {
		xml := strings.Repeat("<item>a&b</item> ", 4250)
		text := xml + strings.Repeat("x", n-len(prefix)-len(suffix)-len(xml))
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got chatRequest
			if json.NewDecoder(r.Body).Decode(&got) != nil || got.Model != model || len(got.Messages) != 3 || got.Messages[2].ToolCallID != "c1" || !bytes.Equal(got.Messages[2].Content, []byte(`"`+text+`"`)) || got.StreamOptions == nil || !got.StreamOptions.IncludeUsage {
				t.Error("tool history was escaped, truncated or changed")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sseChatResponse())
		}))
		cat := inferenceCatalogForURL(up.URL)
		cat.dispatch.Targets[0].Provider = catalog.ProviderVLLM
		cat.dispatch.Targets[0].UpstreamModelID = model
		meter := &fakeMeter{}
		svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/v1/chat/completions", io.MultiReader(strings.NewReader(prefix), strings.NewReader(text), strings.NewReader(suffix)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", deepSeekAgent)
		w := httptest.NewRecorder()
		svc.ServeChat(w, req, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
		up.Close()
		if w.Code != 200 || !strings.Contains(w.Body.String(), "[DONE]") || len(meter.attempts) != 1 || len(meter.finals) != 1 || meter.finals[0].Usage == nil || meter.finals[0].Usage.InputTokens != 5 || meter.finals[0].Usage.OutputTokens != 2 {
			t.Fatalf("size %d: status=%d or incorrect metering", n, w.Code)
		}
	}
}

func TestRewriteOverflowIsClientError(t *testing.T) {
	// Go still escapes U+2028 in string fields even with HTML escaping off.
	body := `{"model":"m","messages":[{"role":"assistant","content":"private-marker","reasoning_content":"` + strings.Repeat("\u2028", upstreamhttp.MaxInferenceBodyBytes/6+1) + `"},{"role":"user","content":"x"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer credential-marker")
	var logs bytes.Buffer
	cat := inferenceCatalogForURL("http://127.0.0.1:1")
	meter := &fakeMeter{}
	svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	svc.ServeChat(w, req, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
	if w.Code != 413 || !strings.Contains(w.Body.String(), "request_too_large") || cat.callback != 0 || len(meter.attempts) != 0 || len(meter.finals) != 1 || meter.finals[0].HTTPStatus != 413 || meter.finals[0].Usage != nil || meter.finals[0].ErrorCode != "request_too_large" {
		t.Fatalf("unexpected rejection: status=%d callbacks=%d", w.Code, cat.callback)
	}
	var event struct {
		Stage string
		Bytes int
		Limit int `json:"limit_bytes"`
	}
	if json.Unmarshal(logs.Bytes(), &event) != nil || event.Stage != "rewrite" || event.Bytes <= event.Limit || event.Limit != 17<<20 || logs.Len() > 512 || strings.Contains(logs.String()+w.Body.String(), "-marker") {
		t.Fatal("missing or unsafe rejection metadata")
	}
}

func TestLongTranslatedTextPreservesMarkup(t *testing.T) {
	text := strings.Repeat("<a>&", (1<<18)+1)
	raw := []byte(`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"` + text + `"}]}]}`)
	response, _, err := translateResponses(raw)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"m","max_tokens":32,"messages":[{"role":"user","content":"`+text+`"}]}`))
	req.Header.Set("Content-Type", "application/json")
	claude, _, _, err := readClaudeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []chatRequest{response, claude.translated} {
		b, err := rewriteChatUpstreamRequest(c, "target")
		if err != nil || !bytes.Contains(b, []byte(text)) {
			t.Fatal("translated markup changed")
		}
	}
}

func TestSizeErrorAfterQueueHeartbeat(t *testing.T) {
	for _, endpoint := range []metering.Endpoint{metering.EndpointChatCompletions, metering.EndpointMessages, metering.EndpointResponses} {
		for _, code := range []string{"request_too_large", "image_limit_exceeded"} {
			w := httptest.NewRecorder()
			w.WriteHeader(http.StatusOK)
			q := queueWriter{ResponseWriter: w, committed: true}
			q.fail(endpoint, code, "shorten input")
			body := w.Body.String()
			if !strings.Contains(body, code) || !strings.Contains(body, "shorten input") || strings.Contains(body, "server_error") || strings.Contains(body, "api_error") || strings.Contains(body, "[DONE]") {
				t.Fatalf("unexpected %s error frame for %s", code, endpoint)
			}
		}
	}
}
