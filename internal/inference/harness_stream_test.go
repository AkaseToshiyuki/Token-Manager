package inference

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHarnessFlushesToolBeforeNextUpstreamChunk(t *testing.T) {
	for _, protocol := range []string{"chat", "messages"} {
		t.Run(protocol, func(t *testing.T) {
			reader, writer := io.Pipe()
			defer writer.Close()
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				defer reader.Close()
				if protocol == "chat" {
					_, _ = forwardChatSSE(w, reader, false, "logical", time.Now)
				} else {
					_, _ = claudeResponder{}.forwardClaudeSSE(w, reader, "logical", time.Now)
				}
			}))
			defer relay.Close()
			go func() { _, _ = io.WriteString(writer, wire(toolHead)) }()
			// The upstream never writes a second event. A buffering regression
			// must time out rather than accidentally pass after end-of-stream.
			client := http.Client{Timeout: 3 * time.Second}
			defer writer.Close()
			resp, err := client.Get(relay.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				if strings.Contains(sc.Text(), `"arguments":"{\"n\":"`) || strings.Contains(sc.Text(), `"partial_json":"{\"n\":"`) {
					return
				}
			}
			t.Fatal("no live argument fragment", sc.Err())
		})
	}
}
func TestParallelClaudeToolStreamBlocks(t *testing.T) {
	const other = `{"id":"stream","choices":[{"delta":{"tool_calls":[{"index":1,"type":"function","id":"call_2","function":{"name":"read","arguments":"{\"k\":"}}]}}]}`
	const middle = `{"id":"stream","choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"7}"}}]}}]}`
	w := httptest.NewRecorder()
	obs, err := claudeResponder{}.forwardClaudeSSE(w, strings.NewReader(wire(toolHead, other, middle, toolTail, toolUsage, "[DONE]")), "logical", time.Now)
	if err != nil || !obs.Completed || !obs.UsageObserved || obs.InputTokens != 7 || obs.OutputTokens != 2 {
		t.Fatalf("%+v %v", obs, err)
	}
	active := -1
	var ids, names, args []string
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev struct {
			Type  string
			Index int
			Block struct{ ID, Name string } `json:"content_block"`
			Delta struct {
				Part string `json:"partial_json"`
			}
		}
		if err := json.Unmarshal([]byte(line[6:]), &ev); err != nil {
			t.Fatal(err)
		}
		switch ev.Type {
		case "content_block_start":
			if active != -1 || ev.Index != len(ids) {
				t.Fatal("overlapping blocks")
			}
			active = ev.Index
			ids = append(ids, ev.Block.ID)
			names = append(names, ev.Block.Name)
			args = append(args, "")
		case "content_block_delta":
			if active < 0 || ev.Index != active {
				t.Fatal("misdirected delta")
			}
			args[active] += ev.Delta.Part
		case "content_block_stop":
			if active < 0 || ev.Index != active {
				t.Fatal("out-of-order stop")
			}
			active = -1
		}
	}
	if active != -1 || strings.Join(ids, ",") != "call_1,call_2" || strings.Join(names, ",") != "double,read" || strings.Join(args, ";") != `{"n":3};{"k":7}` {
		t.Fatalf("blocks: %v %v %v", ids, names, args)
	}
	for _, bad := range []string{
		wire(toolHead), wire(toolHead, toolUsage, "[DONE]"),
		wire(toolHead, toolTail, `{"error":{"message":"synthetic"}}`, "[DONE]"),
		wire(toolHead, strings.Replace(toolTail, "3}", "", 1), toolUsage, "[DONE]"),
		wire(toolHead, strings.Replace(other, "call_2", "call_1", 1)),
		wire(toolHead, strings.Replace(other, `"index":1`, `"index":128`, 1)),
	} {
		w = httptest.NewRecorder()
		obs, err = claudeResponder{}.forwardClaudeSSE(w, strings.NewReader(bad), "logical", time.Now)
		if err == nil || obs.Completed || strings.Contains(w.Body.String(), "event: message_stop") {
			t.Fatal("malformed tool stream completed")
		}
	}
}
func TestClaudeToolJSON(t *testing.T) {
	w := httptest.NewRecorder()
	raw := `{"id":"x","choices":[{"message":{"content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{\"k\":2}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`
	obs, err := claudeResponder{}.forwardClaudeJSON(w, strings.NewReader(raw), "logical", time.Now)
	if err != nil || !obs.Completed || !strings.Contains(w.Body.String(), `"input":{"k":2}`) || !strings.Contains(w.Body.String(), `"stop_reason":"tool_use"`) {
		t.Fatal("invalid Messages tool JSON", err)
	}
}
func TestHarnessRejectsUnmatchedHistories(t *testing.T) {
	for _, body := range []string{
		`{"model":"a","store":true,"messages":[{"role":"user","content":"x"}]}`,
		`{"model":"a","messages":[{"role":"tool","tool_call_id":"other","content":"x"}]}`,
		`{"model":"a","messages":[{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"b","content":"x"}]}`,
		`{"model":"a","tool_choice":{"type":"function","function":{"name":"missing"}},"messages":[{"role":"user","content":"x"}]}`,
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if _, _, _, err := readChatRequest(r); err == nil {
			t.Fatal("invalid call accepted")
		}
	}
}

func TestClaudeRequiredToolOptionsAndErrorResult(t *testing.T) {
	body := `{"model":"logical","max_tokens":16,"system":[{"type":"text","text":"fixture","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"read","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"read","disable_parallel_tool_use":true},"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"read","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","is_error":true,"content":[{"type":"text","text":"unavailable"}]},{"type":"text","text":"again"}]}]}`
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	parsed, _, _, err := readClaudeRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := rewriteChatUpstreamRequest(parsed.translated, "physical")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Parallel *bool           `json:"parallel_tool_calls"`
		Choice   namedToolChoice `json:"tool_choice"`
		Messages []struct {
			Role    string
			Content *string
			ID      string `json:"tool_call_id"`
		}
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	m := got.Messages
	if got.Parallel == nil || *got.Parallel || got.Choice.Type != "function" || got.Choice.Function.Name != "read" || len(m) != 4 || m[0].Role != "system" || m[0].Content == nil || *m[0].Content != "fixture" || m[2].Role != "tool" || m[2].ID != "a" || m[2].Content == nil || *m[2].Content != "Tool error: unavailable" || m[3].Role != "user" || m[3].Content == nil || *m[3].Content != "again" {
		t.Fatal("lost tool choice, result or following text")
	}
}
func TestChatAssistantReplayOnly(t *testing.T) {
	body := `{"model":"logical","messages":[{"role":"assistant","content":"a","reasoning_content":"fixture"}]}`
	for _, role := range []string{"assistant", "user"} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(strings.Replace(body, "assistant", role, 1)))
		r.Header.Set("Content-Type", "application/json")
		parsed, _, _, err := readChatRequest(r)
		if role == "user" {
			if err == nil {
				t.Fatal("user reasoning field accepted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		raw, err := rewriteChatUpstreamRequest(parsed, "physical")
		if err != nil || !strings.Contains(string(raw), `"reasoning_content":"fixture"`) {
			t.Fatal("assistant replay field lost")
		}
	}
}
