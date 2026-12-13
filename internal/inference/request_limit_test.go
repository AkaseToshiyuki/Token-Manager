package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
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
			for _, kind := range []string{"declared", "nonmedia", "invalid"} {
				body := protocol.body
				if kind == "nonmedia" {
					body += strings.Repeat(" ", maximumChatRequestBytes+1-len(body))
				}
				if kind == "invalid" {
					body = "{"
				}
				reader := strings.NewReader(body)
				req := httptest.NewRequest("POST", protocol.path, reader)
				req.Header.Set("Content-Type", "application/json")
				if kind == "declared" {
					req.ContentLength = maximumVisionRequestBytes + 1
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
	reader := strings.NewReader(strings.Repeat(" ", maximumVisionRequestBytes+2))
	r := httptest.NewRequest("POST", "/", io.NopCloser(reader))
	r.Header.Set("Content-Type", "application/json")
	if raw, err := readInferenceBody(r); err != errRequestTooLarge || raw != nil || reader.Len() != 1 {
		t.Fatalf("unbounded read: remaining=%d, error=%v", reader.Len(), err)
	}
}
