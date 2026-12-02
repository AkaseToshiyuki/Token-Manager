package inference

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadClaudeRequestTranslatesSupportedTextSubset(t *testing.T) {
	body := `{"model":"logical/chat","max_tokens":2048,"system":"be concise","messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"}],"stream":true,"temperature":0.5,"top_p":0.8,"stop_sequences":["END"],"metadata":{"user_id":"tenant"}}`
	request := httptest.NewRequest("POST", "http://tokenmanager.test/v1/messages", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	parsed, raw, work, err := readClaudeRequest(request)
	if err != nil || parsed.Model != "logical/chat" || !parsed.Stream || work <= 0 {
		t.Fatalf("parsed=%+v work=%v err=%v", parsed, work, err)
	}
	translated, err := rewriteClaudeRequest(parsed, "physical/model")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range [][]byte{
		[]byte(`"model":"physical/model"`), []byte(`"role":"system"`),
		[]byte(`"max_tokens":2048`), []byte(`"stop":["END"]`), []byte(`"user":"tenant"`),
		[]byte(`"stream_options":{"include_usage":true}`),
	} {
		if !bytes.Contains(translated, expected) {
			t.Fatalf("translated request missing %s: %s", expected, translated)
		}
	}
	if bytes.Contains(translated, []byte("logical/chat")) || len(raw) == 0 {
		t.Fatalf("translation/raw = %s/%d", translated, len(raw))
	}
}

func TestReadClaudeRequestRejectsUnsupportedShapes(t *testing.T) {
	tests := map[string]string{
		"missing max tokens":   `{"model":"a","messages":[{"role":"user","content":"x"}]}`,
		"invalid system block": `{"model":"a","max_tokens":1,"system":[{"type":"image","text":"x"}],"messages":[{"role":"user","content":"x"}]}`,
		"wrong-role tool use":  `{"model":"a","max_tokens":1,"messages":[{"role":"user","content":[{"type":"tool_use","id":"a","name":"f","input":{}}]}]}`,
		"system role":          `{"model":"a","max_tokens":1,"messages":[{"role":"system","content":"x"}]}`,
		"server tools":         `{"model":"a","max_tokens":1,"messages":[{"role":"user","content":"x"}],"tools":[{"type":"web_search"}]}`,
		"top k":                `{"model":"a","max_tokens":1,"messages":[{"role":"user","content":"x"}],"top_k":1}`,
		"unknown metadata":     `{"model":"a","max_tokens":1,"messages":[{"role":"user","content":"x"}],"metadata":{"other":"x"}}`,
		"empty stop":           `{"model":"a","max_tokens":1,"messages":[{"role":"user","content":"x"}],"stop_sequences":[""]}`,
		"temperature":          `{"model":"a","max_tokens":1,"messages":[{"role":"user","content":"x"}],"temperature":2}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest("POST", "http://tokenmanager.test/v1/messages", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			if _, _, _, err := readClaudeRequest(request); err == nil {
				t.Fatal("unsupported Claude request was accepted")
			}
		})
	}
}

func TestClaudeSchedulerCapsWorkButQuotaReservesDeclaredMaximum(t *testing.T) {
	request := claudeRequest{MaxTokens: maximumOutputTokens}
	if work := estimatedClaudeWork(request, 4); work != maximumEstimatedOutput+1 {
		t.Fatalf("estimated work = %v", work)
	}
	if tokens := estimatedClaudeTokens(request, 4); tokens != maximumOutputTokens+1 {
		t.Fatalf("quota estimate = %d", tokens)
	}
}
