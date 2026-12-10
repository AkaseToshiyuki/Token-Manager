package inference

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadChatRequestAcceptsSupportedShapeAndRewritesOnlyModel(t *testing.T) {
	body := `{"model":"logical/chat","messages":[{"role":"system","content":"safe"},{"role":"user","content":"hello","name":"caller-1"}],"stream":true,"temperature":0.7,"top_p":0.9,"max_completion_tokens":9000,"stop":["END"],"n":1,"presence_penalty":1,"frequency_penalty":-1,"seed":7,"user":"tenant","stream_options":{"include_usage":true}}`
	request := httptest.NewRequest("POST", "http://tokenmanager.test/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	parsed, raw, estimated, err := readChatRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Model != "logical/chat" || !parsed.Stream || len(parsed.Messages) != 2 || estimated <= 0 || estimated > float64(maximumEstimatedOutput+len(raw)) {
		t.Fatalf("parsed=%+v estimated=%v", parsed, estimated)
	}
	rewritten, err := rewriteChatModel(parsed, "physical/model")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rewritten, []byte("logical/chat")) || !bytes.Contains(rewritten, []byte(`"model":"physical/model"`)) ||
		!bytes.Contains(rewritten, []byte(`"content":"hello"`)) {
		t.Fatalf("rewritten request = %s", rewritten)
	}
}

func TestRewriteChatUpstreamRequestForcesStreamingUsage(t *testing.T) {
	request := chatRequest{Model: "logical/chat", Stream: true, Messages: []chatMessage{{Role: "user", Content: []byte(`"hello"`)}}}
	rewritten, err := rewriteChatUpstreamRequest(request, "physical/model")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(rewritten, []byte(`"stream_options":{"include_usage":true}`)) {
		t.Fatalf("upstream request omitted internal usage option: %s", rewritten)
	}
	if request.StreamOptions != nil {
		t.Fatal("upstream rewrite mutated the caller response preference")
	}
}

func stringPointer(value string) *string { return &value }

func TestReadChatRequestRejectsUnsupportedOrAmbiguousShapes(t *testing.T) {
	valid := `{"model":"chat","messages":[{"role":"user","content":"hello"}]}`
	tests := map[string]struct {
		body        string
		contentType string
		query       string
		encoding    string
	}{
		"missing content type":   {body: valid},
		"wrong content type":     {body: valid, contentType: "text/plain"},
		"query":                  {body: valid, contentType: "application/json", query: "?secret=x"},
		"content encoding":       {body: valid, contentType: "application/json", encoding: "gzip"},
		"duplicate key":          {body: `{"model":"a","model":"b","messages":[{"role":"user","content":"x"}]}`, contentType: "application/json"},
		"unknown tool type":      {body: `{"model":"a","messages":[{"role":"user","content":"x"}],"tools":[{"type":"server_tool"}]}`, contentType: "application/json"},
		"tool role":              {body: `{"model":"a","messages":[{"role":"tool","content":"x"}]}`, contentType: "application/json"},
		"image content":          {body: `{"model":"a","messages":[{"role":"user","content":[{"type":"image","text":"x"}]}]}`, contentType: "application/json"},
		"missing content":        {body: `{"model":"a","messages":[{"role":"user"}]}`, contentType: "application/json"},
		"two token limits":       {body: `{"model":"a","messages":[{"role":"user","content":"x"}],"max_tokens":1,"max_completion_tokens":1}`, contentType: "application/json"},
		"multiple choices":       {body: `{"model":"a","messages":[{"role":"user","content":"x"}],"n":2}`, contentType: "application/json"},
		"options without stream": {body: `{"model":"a","messages":[{"role":"user","content":"x"}],"stream_options":{"include_usage":true}}`, contentType: "application/json"},
		"invalid temperature":    {body: `{"model":"a","messages":[{"role":"user","content":"x"}],"temperature":3}`, contentType: "application/json"},
		"empty stop":             {body: `{"model":"a","messages":[{"role":"user","content":"x"}],"stop":[]}`, contentType: "application/json"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest("POST", "http://tokenmanager.test/v1/chat/completions"+test.query, strings.NewReader(test.body))
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}
			if test.encoding != "" {
				request.Header.Set("Content-Encoding", test.encoding)
			}
			if _, _, _, err := readChatRequest(request); err == nil {
				t.Fatal("unsupported request was accepted")
			}
		})
	}
}

func TestReadChatRequestEnforcesBodyLimitAndWorkCap(t *testing.T) {
	large := strings.Repeat("x", maximumChatRequestBytes+1)
	request := httptest.NewRequest("POST", "http://tokenmanager.test/v1/chat/completions", strings.NewReader(large))
	request.Header.Set("Content-Type", "application/json")
	if _, _, _, err := readChatRequest(request); err == nil {
		t.Fatal("oversized request was accepted")
	}

	maximum := 1_000_000
	parsed := chatRequest{MaxTokens: &maximum}
	if work := estimatedChatWork(parsed, 4); work != maximumEstimatedOutput+1 {
		t.Fatalf("estimated work = %v", work)
	}
	if tokens := estimatedChatTokens(parsed, 4); tokens.input != 1 || tokens.total() != int64(maximum+1) {
		t.Fatalf("quota estimate = %+v", tokens)
	}

	deep := strings.Repeat(`{"nested":`, 66) + `0` + strings.Repeat(`}`, 66)
	if err := rejectDuplicateJSONKeys([]byte(deep)); err == nil {
		t.Fatal("excessively nested JSON was accepted")
	}
}
