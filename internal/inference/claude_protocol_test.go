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
	translated, err := rewriteChatUpstreamRequest(parsed.translated, "physical/model")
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

// tool_result.content 是可选字段：null、[] 与字段省略三种空结果写法必须
// 等价；assistant 消息中 tool_use 之后的 text 块与响应侧并存语义一致。
func TestReadClaudeRequestAcceptsEmptyToolResultsAndTextAfterToolUse(t *testing.T) {
	for name, content := range map[string]string{
		"null":  `{"type":"tool_result","tool_use_id":"t1","content":null}`,
		"empty": `{"type":"tool_result","tool_use_id":"t1","content":[]}`,
	} {
		body := `{"model":"logical/chat","max_tokens":64,"messages":[` +
			`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"f","input":{}},{"type":"text","text":"note"}]},` +
			`{"role":"user","content":[` + content + `]}]}`
		request := httptest.NewRequest("POST", "http://tokenmanager.test/v1/messages", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		parsed, _, _, err := readClaudeRequest(request)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		translated, err := rewriteChatUpstreamRequest(parsed.translated, "physical/model")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Contains(translated, []byte(`"tool_calls"`)) || !bytes.Contains(translated, []byte(`"content":"note"`)) {
			t.Fatalf("%s: assistant text after tool_use lost: %s", name, translated)
		}
		if !bytes.Contains(translated, []byte(`"role":"tool"`)) || !bytes.Contains(translated, []byte(`"content":""`)) {
			t.Fatalf("%s: empty tool result not translated: %s", name, translated)
		}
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
	if tokens := estimatedClaudeTokens(request, 4); tokens.input != 1 || tokens.total() != maximumOutputTokens+1 {
		t.Fatalf("quota estimate = %+v", tokens)
	}
}

func TestClaudeDesktopOptions(t *testing.T) {
	for _, tc := range []struct {
		options string
		ok      bool
	}{
		{`"thinking":{"type":"disabled"}`, true},
		{`"thinking":{"type":"disabled"},"output_config":{"effort":"medium"}`, false},
		{`"thinking":{"type":"adaptive","budget_tokens":4000}`, false},
		{`"thinking":{"type":"bogus"}`, false},
		{`"output_config":{"effort":"bogus"}`, false},
		{`"output_config":{"effort":"None"}`, false},
		{`"output_config":{"effort":"off"}`, false},
		{`"output_config":{}`, false},
		{`"output_config":{"format":{}}`, false},
		{`"tools":[{"name":"lookup","input_schema":{},"defer_loading":"yes"}]`, false},
	} {
		body := `{"model":"m","max_tokens":64,"messages":[{"role":"user","content":"x"}],` + tc.options + `}`
		req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		p, _, _, err := readClaudeRequest(req)
		if (err == nil) != tc.ok || tc.ok && (p.translated.EnableThinking == nil || *p.translated.EnableThinking) {
			t.Errorf("unexpected mapping: %s", tc.options)
		}
	}
}

func TestClaudeToolReferenceResult(t *testing.T) {
	body := `{"model":"m","max_tokens":64,"messages":[
 {"role":"assistant","content":[{"type":"tool_use","name":"ToolSearch","id":"id","input":{}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"id","content":[{"type":"tool_reference","tool_name":"lookup"}]}]}]}`
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	p, _, _, err := readClaudeRequest(req)
	if err != nil || len(p.translated.Tools) != 0 || len(p.translated.Messages) != 2 || p.translated.Messages[1].ToolCallID != "id" || !bytes.Contains(p.translated.Messages[1].Content, []byte("lookup")) {
		t.Fatal("invalid tool search history")
	}
}

func TestClaudeDesktopToolDiscovery(t *testing.T) {
	const body = `{"model":"m","max_tokens":32000,"system":"setup","messages":[
 {"role":"user","content":[{"type":"text","text":"x"}]},
 {"role":"system","content":"catalog"},
 {"role":"assistant","content":[{"type":"tool_use","name":"ToolSearch","id":"t1","input":{"query":"select:lookup"}}]},
 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"tool_reference","tool_name":"lookup"}]}]}],
 "tools":[{"name":"ToolSearch","input_schema":{}},{"name":"DeferredToolPlaceholder","defer_loading":true,"input_schema":{}},{"name":"lookup","input_schema":{},"defer_loading":true}]}`
	read := func(s string) (claudeRequest, error) {
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(s))
		r.Header.Set("Content-Type", "application/json")
		p, _, _, e := readClaudeRequest(r)
		return p, e
	}
	p, err := read(body)
	if err != nil {
		t.Fatal(err)
	}
	c := p.translated
	if len(c.Tools) != 2 || c.Tools[1].Function.Name != "lookup" || len(c.Messages) != 5 || c.Messages[2].Role != "system" || c.Messages[4].ToolCallID != "t1" {
		t.Fatal("lost tool context or placeholder leaked")
	}
	for _, s := range []string{
		strings.Replace(body, `"catalog"`, `[{"type":"tool_use","name":"x","id":"i","input":{}}]`, 1),
		strings.Replace(body, `"catalog"`, `""`, 1),
		strings.Replace(body, `{"role":"user","content":[{"type":"tool_result"`, `{"role":"system","content":"x"},{"role":"user","content":[{"type":"tool_result"`, 1),
	} {
		if _, err := read(s); err == nil {
			t.Fatal("accepted invalid system turn")
		}
	}
}
