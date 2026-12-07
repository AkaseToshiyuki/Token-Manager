package inference

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
)

var sessionHashKey = func() [32]byte {
	var key [32]byte
	rand.Read(key[:])
	return key
}()

func sessionAffinity(request *http.Request, keyID string, chat chatRequest) string {
	var seed []byte
	source := "session"
	for _, name := range []string{"X-Session-Affinity", "X-Session-ID", "Session_Id", "X-OpenCode-Session-Id"} {
		v := strings.TrimSpace(request.Header.Get(name))
		if v != "" && len(v) <= 512 {
			seed = []byte(v)
			break
		}
	}
	if len(seed) == 0 && chat.PromptCacheKey != "" {
		source = "cache"
		seed = []byte(chat.PromptCacheKey)
	}
	if len(seed) == 0 && strings.HasPrefix(strings.ToLower(request.UserAgent()), "deepseek-harness/") {
		source = "prefix"
		for _, m := range chat.Messages {
			if m.Role != "user" {
				continue
			}
			var compact bytes.Buffer
			if len(m.Content) > 0 && json.Compact(&compact, m.Content) == nil {
				seed = compact.Bytes()
			}
			break
		}
	}
	if len(seed) == 0 {
		return ""
	}
	digest := hmac.New(sha256.New, sessionHashKey[:])
	for _, v := range []string{keyID, chat.Model, source} {
		digest.Write([]byte(v))
		digest.Write([]byte{0})
	}
	digest.Write(seed)
	return string(digest.Sum(nil))
}
