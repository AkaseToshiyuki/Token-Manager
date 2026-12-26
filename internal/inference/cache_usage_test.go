package inference

import (
	"context"
	"encoding/json"

	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const cacheFinish = `{"id":"x","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`

func TestCacheUsageTranslation(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		read, write int64
	}{
		{"missing", "", -1, -1},
		{"null", `,"prompt_tokens_details":null`, -1, -1},
		{"zero", `,"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":6`, 0, -1},
		{"valid", `,"prompt_tokens_details":{"cached_tokens":4,"created_cache_tokens":1}`, 4, 1},
		{"alias", `,"prompt_cache_hit_tokens":4,"prompt_tokens_details":{"audio_tokens":1}`, 4, -1},
		{"top", `,"cached_tokens":5`, 5, -1},
		{"excess-alias", `,"prompt_cache_hit_tokens":78`, -1, -1},
		{"excess-top", `,"cached_tokens":8`, -1, -1},
		{"excess-details", `,"prompt_tokens_details":{"cached_tokens":8}`, -1, -1},
		{"negative", `,"prompt_tokens_details":{"cached_tokens":-1}`, -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage := `{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9` + tc.extra + `}`
			chunk := `{"id":"x","choices":[],"usage":` + usage + `}`
			upstream := func(stream bool) upstreamhttp.StreamingResponse {
				media := "application/json"
				body := `{"id":"x","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":` + usage + `}`
				if stream {
					media = "text/event-stream"
					body = wire(cacheFinish, chunk, "[DONE]")
				}
				return upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {media}}, Body: strings.NewReader(body)}
			}
			wantCached := max(0, tc.read)
			if strings.HasPrefix(tc.name, "excess-") {
				wantCached = 7
			}
			for _, stream := range []bool{false, true} {
				chat, err := forwardChatResponse(httptest.NewRecorder(), upstream(stream), stream, true, "local", time.Now)
				if err != nil || chat.CachedInputTokens != wantCached {
					t.Fatalf("chat stream=%t metered cache=%d want %d: %v", stream, chat.CachedInputTokens, wantCached, err)
				}
				w := httptest.NewRecorder()
				obs, err := claudeResponder{}.forwardClaudeResponse(w, upstream(stream), stream, "local", time.Now)
				if err != nil || !obs.UsageObserved || obs.InputTokens != 7 || obs.OutputTokens != 2 || obs.CachedInputTokens != wantCached {
					t.Fatalf("messages metering: %+v %v", obs, err)
				}
				var msg struct{ Usage map[string]int64 }
				if stream {
					readUsageEvent(t, w.Body.String(), "message_delta", &msg)
				} else if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil {
					t.Fatal(err)
				}
				checkCacheCounter(t, msg.Usage, "cache_read_input_tokens", tc.read)
				checkCacheCounter(t, msg.Usage, "cache_creation_input_tokens", tc.write)
				if msg.Usage["input_tokens"] != 7-max(0, tc.read)-max(0, tc.write) || msg.Usage["output_tokens"] != 2 {
					t.Fatal("incorrect Messages totals", msg.Usage)
				}
				w = httptest.NewRecorder()
				obs, err = forwardResponses(w, upstream(true), "local", stream, chatRequest{}, time.Now)
				if err != nil || obs.InputTokens != 7 || obs.OutputTokens != 2 || obs.CachedInputTokens != wantCached {
					t.Fatal("Responses metering", obs, err)
				}
				var resp struct {
					Usage struct {
						Input   int64            `json:"input_tokens"`
						Details map[string]int64 `json:"input_tokens_details"`
					}
				}
				if stream {
					evt := struct {
						Response any `json:"response"`
					}{&resp}
					readUsageEvent(t, w.Body.String(), "response.completed", &evt)
				} else if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				if resp.Usage.Input != 7 {
					t.Fatal("incorrect Responses total", resp)
				}
				checkCacheCounter(t, resp.Usage.Details, "cached_tokens", tc.read)
			}
			if tc.name == "alias" {
				w := httptest.NewRecorder()
				_, err := forwardChatResponse(w, upstream(false), false, true, "local", time.Now)
				var chat struct {
					Usage struct {
						Alias   int              `json:"prompt_cache_hit_tokens"`
						Details map[string]int64 `json:"prompt_tokens_details"`
					}
				}
				if err != nil || json.Unmarshal(w.Body.Bytes(), &chat) != nil || chat.Usage.Alias != 4 || chat.Usage.Details["audio_tokens"] != 1 || chat.Usage.Details["cached_tokens"] != 4 {
					t.Fatal("chat alias or sibling details lost")
				}
			}
		})
	}
}

func readUsageEvent(t *testing.T, body, event string, dst any) {
	t.Helper()
	for _, block := range strings.Split(body, "\n\n") {
		_, data, ok := strings.Cut(block, "event: "+event+"\ndata: ")
		if ok {
			if err := json.Unmarshal([]byte(data), dst); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("missing SSE event", event)
}
func checkCacheCounter(t *testing.T, values map[string]int64, key string, want int64) {
	t.Helper()
	value, exists := values[key]
	if exists != (want >= 0) || exists && value != want {
		t.Fatalf("%s = %v (present=%v), expected %d", key, value, exists, want)
	}
}

func TestInstalledDSHCacheUsage(t *testing.T) {
	modules := os.Getenv("TOKENMANAGER_DSH_MODULES")
	if modules == "" {
		t.Skip("set TOKENMANAGER_DSH_MODULES")
	}
	var calls atomic.Int32
	fields := []string{`,"prompt_tokens_details":{"cached_tokens":4,"created_cache_tokens":1}`, `,"prompt_tokens_details":{"cached_tokens":0,"created_cache_tokens":0}`, ""}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(fields) {
			t.Error("unexpected DSH request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire(cacheFinish, `{"id":"x","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2`+fields[i]+`}}`, "[DONE]"))
	}))
	defer up.Close()
	svc, err := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(server.NewOpenAIHandler(fixtureAuth{}, nil, svc))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/dsh_adapter_smoke.mjs", modules, gw.URL, "cache")
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "TOKENMANAGER_DSH_ZERO_PATCH=" + os.Getenv("TOKENMANAGER_DSH_ZERO_PATCH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestCumulativePromptDetails(t *testing.T) {
	var s streamPromptUsage
	for _, raw := range []string{
		`{"prompt_tokens":7,"prompt_tokens_details":{"cached_tokens":5}}`,
		`{"prompt_tokens":7,"completion_tokens":3}`,
	} {
		u, err := decodeUsage(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.observe(u)
	}
	if s.read == nil || *s.read != 5 {
		t.Fatal("lost earlier observed details")
	}
	u, err := decodeUsage(json.RawMessage(`{"prompt_tokens":4,"completion_tokens":3}`))
	if err != nil {
		t.Fatal(err)
	}
	s.observe(u)
	if s.read != nil || s.cachedRead() != 0 {
		t.Fatal("reused details from a different input total")
	}
}
