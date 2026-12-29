package inference

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStopCollectionsBoundedBeforeTypedDecoding(t *testing.T) {
	for _, field := range []string{"stop_sequences", "sTop"} {
		for _, n := range []int{4, 5} {
			raw := []byte(fmt.Sprintf(`{"%s":[%s0]}`, field, strings.Repeat("0,", n-1)))
			if err := walkJSON(raw, shapeRequest); (err == nil) != (n == 4) {
				t.Fatalf("%s length %d: %v", field, n, err)
			}
		}
	}
	raw := []byte(`{"tools":[{"function":{"parameters":{"stop":[1,2,3,4,5]}}}]}`)
	if err := walkJSON(raw, shapeRequest); err != nil {
		t.Fatal(err)
	}
}

func historyList(n int, item func(int) string) string {
	items := make([]string, n)
	for i := range items {
		items[i] = item(i)
	}
	return "[" + strings.Join(items, ",") + "]"
}

func TestLongHistoryTranslation(t *testing.T) {
	const count = 2049
	history := strings.Repeat(`{"role":"user","content":"x"},`, count-1)
	parts := historyList(count, func(i int) string { return fmt.Sprintf(`{"type":"text","text":"%d"}`, i) })
	for _, protocol := range []string{"chat", "messages", "responses"} {
		t.Run(protocol, func(t *testing.T) {
			var c chatRequest
			var err error
			last := `{"role":"user","content":` + parts + `}`
			switch protocol {
			case "responses":
				raw := `{"model":"m","instructions":"first","input":[` + history + strings.ReplaceAll(last, `"type":"text"`, `"type":"input_text"`) + `]}`
				c, _, err = translateResponses([]byte(raw))
			case "chat":
				raw := `{"model":"m","messages":[{"role":"system","content":"first"},` + history + last + `]}`
				c, _, _, err = readChatRequest(historyRequest(raw))
			case "messages":
				raw := `{"model":"m","max_tokens":16,"system":` + parts + `,"messages":[` + history + last + `]}`
				var m claudeRequest
				m, _, _, err = readClaudeRequest(historyRequest(raw))
				c = m.translated
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := rewriteChatUpstreamRequest(c, "physical")
			var sent chatRequest
			if err != nil || json.Unmarshal(raw, &sent) != nil || len(sent.Messages) != count+1 || sent.Messages[0].Role != "system" {
				t.Fatalf("lost history during rewrite: %v, %d messages", err, len(sent.Messages))
			}
			got := string(sent.Messages[count].Content)
			if protocol == "messages" {
				var joined strings.Builder
				for i := range count {
					fmt.Fprint(&joined, i)
				}
				if got != string(jsonString(joined.String())) || got != string(sent.Messages[0].Content) {
					t.Fatal("lost text during block conversion")
				}
			} else if got != parts {
				t.Fatal("lost or reordered parts")
			}
		})
	}
}

func historyRequest(raw string) *http.Request {
	r := httptest.NewRequest("POST", "/", strings.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestLargeToolHistory(t *testing.T) {
	const n = 129
	list := func(format string) string {
		return historyList(n, func(i int) string { return fmt.Sprintf(format, i) })
	}
	details := list(`{"type":"reasoning.text","text":"x","index":%d}`)
	calls := list(`{"id":"c%d","type":"function","function":{"name":"f0","arguments":"{}"}}`)
	results := list(`{"role":"tool","tool_call_id":"c%d","content":"ok"}`)
	tools := list(`{"type":"function","function":{"name":"f%d"}}`)
	raw := `{"model":"m","tools":` + tools + `,"messages":[{"role":"assistant","reasoning_details":` + details + `,"tool_calls":` + calls + `},` + results[1:] + `}`
	chat, _, _, err := readChatRequest(historyRequest(raw))
	if err != nil || len(chat.Messages) == 0 || string(chat.Messages[0].ReasoningDetails) != details {
		t.Fatalf("reasoning replay: %v", err)
	}
	if _, _, _, err := readChatRequest(historyRequest(strings.Replace(raw, `"tool_call_id":"c128"`, `"tool_call_id":"missing"`, 1))); err == nil {
		t.Fatal("accepted orphan result")
	}
	defs := list(`{"type":"function","name":"f%d"}`)
	input := list(`{"type":"function_call","call_id":"c%d","name":"f0","arguments":"{}"}`)
	output := list(`{"type":"function_call_output","call_id":"c%d","output":"ok"}`)
	raw = `{"model":"m","tools":[{"type":"namespace","name":"ns","tools":` + defs + `}],"input":` + input[:len(input)-1] + "," + output[1:] + `}`
	resp, _, err := translateResponses([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	defs = list(`{"name":"f%d","input_schema":{"type":"object"}}`)
	uses := list(`{"type":"tool_use","id":"c%d","name":"f0","input":{}}`)
	results = list(`{"type":"tool_result","tool_use_id":"c%d","content":"ok"}`)
	refs := historyList(1025, func(i int) string { return `{"type":"tool_reference","tool_name":"f0"}` })
	results = strings.Replace(results, `"ok"`, refs, 1)
	raw = `{"model":"m","max_tokens":16,"tools":` + defs + `,"messages":[{"role":"assistant","content":` + uses + `},{"role":"user","content":` + results + `}]}`
	claude, _, _, err := readClaudeRequest(historyRequest(raw))
	if err != nil || len(claude.translated.Messages) < 2 || strings.Count(string(claude.translated.Messages[1].Content), "Tool: f0") != 1025 {
		t.Fatalf("nested tool result: %v", err)
	}
	for _, c := range []chatRequest{chat, resp, claude.translated} {
		if len(c.Tools) != n || len(c.Messages) != n+1 || len(c.Messages[0].ToolCalls) != n || c.Messages[n].ToolCallID != "c128" {
			t.Fatal("lost tools or results")
		}
	}
}

func TestLargeToolOutputs(t *testing.T) {
	const n = 129
	raw := []byte(historyList(n, func(i int) string {
		return fmt.Sprintf(`{"index":%d,"id":"c%d","type":"function","function":{"name":"f","arguments":"{}"}}`, i, i)
	}))
	var choice openAIClaudeChoice
	choice.Message.ToolCalls = raw
	if blocks, err := claudeOutputBlocks(choice, "tool_use"); err != nil || len(blocks) != n {
		t.Fatalf("sync blocks: %d, %v", len(blocks), err)
	}
	for _, protocol := range []string{"responses", "messages"} {
		t.Run(protocol, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := responseRelay{w: w, stream: true, id: "resp_test", now: time.Now, parallel: true, allowed: map[string]bool{"f": true}, finish: "tool_calls"}
			c := claudeStreamState{response: w, now: time.Now}
			consume, finish, event := r.toolDeltas, r.close, "event: response.output_item.done"
			if protocol == "messages" {
				consume, finish, event = func(b []byte) error { return c.consumeTools(b) }, c.finishTools, "event: content_block_stop"
			}
			if err := consume(raw); err != nil {
				t.Fatal(err)
			}
			for index, id := range map[int]string{n + 1: "new", n: "c0"} {
				bad := []byte(fmt.Sprintf(`[{"index":%d,"id":"%s","type":"function","function":{"name":"f","arguments":"{}"}}]`, index, id))
				if consume(bad) == nil {
					t.Fatal("accepted sparse index or duplicate id")
				}
			}
			if err := finish(); err != nil || strings.Count(w.Body.String(), event) != n {
				t.Fatalf("incomplete stream: %v", err)
			}
		})
	}
}
