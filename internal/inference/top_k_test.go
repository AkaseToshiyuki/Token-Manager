package inference

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatOptionalLocalTopK(t *testing.T) {
	for _, v := range []string{"0", "1", "64", "65536", "65537", "1.5"} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":"hi"}],"top_k":%s}`, v)))
		r.Header.Set("Content-Type", "application/json")
		p, _, _, err := readChatRequest(r)
		ok := v == "1" || v == "64" || v == "65536"
		if (err == nil) != ok {
			t.Fatalf("top_k %s validation = %v", v, err)
		}
		if ok {
			body, err := rewriteChatModel(p, "upstream")
			if err != nil || !bytes.Contains(body, []byte(`"top_k":`+v)) {
				t.Fatal("top_k not preserved")
			}
		}
	}
}
