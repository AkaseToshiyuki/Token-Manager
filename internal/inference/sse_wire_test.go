package inference

import (
	"strings"
	"testing"
)

func FuzzWireUniqueMatchesReference(f *testing.F) {
	for _, s := range []string{`{"id":"chunk","choices":[{"delta":{"content":"hi"}}]}`, `{"usage":{"prompt_tokens":1,"completion_tokens":2}}`, "null", `[{"a":1},{"a":2}]`, `{"a":1,"\u0061":2}`, `{"v":"\":","v":3}`, strings.Repeat("[", 70) + "1" + strings.Repeat("]", 70), "not json"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 8192 {
			t.Skip()
		}
		if (uniqueWireJSON([]byte(s)) == nil) != (rejectDuplicateJSONKeys([]byte(s)) == nil) {
			t.Fatalf("unique-key parsers disagree: %q", s)
		}
	})
}
func TestHarnessMultiLineSSEAndLimit(t *testing.T) {
	data := strings.Repeat("a", 5000)
	var got []string
	err := readDataEvents(strings.NewReader(": keepalive\r\ndata: "+data+"\r\ndata: b\r\n\r\ndata: tail"), func(p []byte) error { got = append(got, string(p)); return nil })
	if err != nil || len(got) != 2 || got[0] != data+"\nb" || got[1] != "tail" {
		t.Fatal("bad multiline/EOF handling", err)
	}
	err = readDataEvents(strings.NewReader(":"+strings.Repeat("x", maximumSSEEventBytes)+"\n\n"), func([]byte) error { return nil })
	if err == nil {
		t.Fatal("oversized comment accepted")
	}
}
