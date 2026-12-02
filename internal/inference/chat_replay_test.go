package inference

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestChatReasoningReplayRequest(t *testing.T) {
	details := `[{"type":"reasoning.text","text":"fixture","signature":null,"id":null,"index":0,"format":"fixture"},{"type":"reasoning.summary","summary":"fixture"},{"type":"reasoning.encrypted","data":"Zm9v"}]`
	for _, tc := range []struct{ field, value string }{
		{"reasoning", `"sample"`}, {"reasoning_text", `"sample"`}, {"reasoning_content", `""`}, {"reasoning_details", details},
	} {
		t.Run(tc.field, func(t *testing.T) {
			body := `{"model":"logical","messages":[{"role":"user","content":"one"},{"role":"assistant","content":"response","` + tc.field + `":` + tc.value + `},{"role":"user","content":"合成追问"}]}`
			r := httptest.NewRequest("POST", "/", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			parsed, _, _, err := readChatRequest(r)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := rewriteChatUpstreamRequest(parsed, "physical")
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Model    string
				Messages []map[string]any
			}
			var wantValue any
			if json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte(tc.value), &wantValue) != nil || got.Model != "physical" || len(got.Messages) != 3 || !reflect.DeepEqual(got.Messages[1], map[string]any{"role": "assistant", "content": "response", tc.field: wantValue}) {
				t.Fatal("changed assistant replay metadata")
			}
		})
	}
}

func TestChatRejectsInvalidReasoningReplay(t *testing.T) {
	for _, item := range []string{
		`"role":"user","reasoning_text":"x"`, `"role":"system","reasoning":"x"`, `"role":"developer","reasoning_details":[]`,
		`"role":"assistant","reasoning_history":"x"`, `"role":"assistant","reasoning":{}`, `"role":"assistant","reasoning_details":"x"`,
		`"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"x","salt":"x"}]`,
		`"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"a","text":"b"}]`,
		`"role":"assistant","reasoning_details":[{"type":"reasoning.text","text":"x","index":-1}]`,
		`"role":"assistant","reasoning_details":[{"type":"reasoning.summary","text":"x"}]`,
		`"role":"assistant","reasoning_details":[{"type":"reasoning.encrypted","data":true}]`,
		`"role":"assistant","reasoning_details":[{"type":"unknown","text":"x"}]`,
		`"role":"assistant","reasoning_details":[` + strings.Repeat(`{"type":"reasoning.text","text":"a"},`, 128) + `{"type":"reasoning.text","text":"a"}]`,
	} {
		body := `{"model":"logical","messages":[{"content":"fixture",` + item + `}]}`
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if _, _, _, err := readChatRequest(r); err == nil {
			t.Fatal("invalid history accepted")
		}
	}
}
