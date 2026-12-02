package inference

import (
	"strings"
	"testing"
)

func TestRequestCollectionsBoundedBeforeTypedDecoding(t *testing.T) {
	for _, field := range []struct {
		path  string
		end   string
		limit int
	}{
		{`{"mEssages":`, "}", maximumMessages},
		{`{"tools":`, "}", maxToolCalls},
		{`{"stop_sequences":`, "}", maximumStopSequences},
		{`{"stop":`, "}", maximumStopSequences},
		{`{"messages":[{"tool_calls":`, "}]}", maxToolCalls},
		{`{"messages":[{"reasoning_details":`, "}]}", maxToolCalls},
		{`{"messages":[{"content":`, "}]}", maximumMessages},
		{`{"system":`, "}", maximumMessages},
		{`{"messages":[{"content":[{"type":"tool_result","content":`, "}]}]}", maximumMessages},
	} {
		for _, n := range []int{field.limit, field.limit + 1} {
			raw := []byte(field.path + "[" + strings.Repeat("0,", n-1) + "0]" + field.end)
			if err := walkJSON(raw, shapeRequest); (err == nil) != (n == field.limit) {
				t.Fatalf("collection %s length %d: %v", field.path, n, err)
			}
		}
	}
	// stop here belongs to the caller's schema, not the protocol.
	raw := []byte(`{"tools":[{"function":{"parameters":{"stop":[1,2,3,4,5]}}}]}`)
	if err := walkJSON(raw, shapeRequest); err != nil {
		t.Fatal(err)
	}
}
