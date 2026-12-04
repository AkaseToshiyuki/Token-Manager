package inference

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChatAffinityAcrossReplayAndKeys(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("User-Agent", "deepseek-harness/test")
	c := chatRequest{Model: "route", Messages: []chatMessage{{Role: "system", Content: json.RawMessage(`"s"`)}, {Role: "user", Content: json.RawMessage(`"fixture"`)}}}
	seed := sessionAffinity(req, "key-a", c)
	c.Messages = append(c.Messages, chatMessage{Role: "assistant", Content: json.RawMessage(`"a"`)}, chatMessage{Role: "user", Content: json.RawMessage(`"b"`)})
	if seed == "" || seed != sessionAffinity(req, "key-a", c) || seed == sessionAffinity(req, "key-b", c) {
		t.Fatal("unstable or unscoped history")
	}
	req.Header.Set("User-Agent", "generic")
	if sessionAffinity(req, "key-a", c) != "" {
		t.Fatal("unexpected implicit session")
	}
	req.Header.Set("X-Session-Affinity", "one")
	a := sessionAffinity(req, "key-a", c)
	req.Header.Set("X-Session-Affinity", "two")
	if a == "" || a == sessionAffinity(req, "key-a", c) {
		t.Fatal("explicit sessions collided")
	}
	req = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"route","messages":[{"role":"user","content":"fixture"}],"prompt_cache_key":"client-affinity"}`))
	req.Header.Set("Content-Type", "application/json")
	chat, _, _, err := readChatRequest(req)
	if err != nil || sessionAffinity(req, "key-a", chat) == "" {
		t.Fatalf("cache key rejected: %v", err)
	}
	body, err := rewriteChatModel(chat, "upstream")
	if err != nil || bytes.Contains(body, []byte("client-affinity")) {
		t.Fatal("leaked routing hint")
	}
}
