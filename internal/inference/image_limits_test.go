package inference

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

func TestImageLimitOwnedByBackend(t *testing.T) {
	testImageHistory(t, visionPNG(t, 8), false)
}

func TestLargeImageHistory(t *testing.T) {
	if os.Getenv("TOKENMANAGER_TEST_LARGE_BODIES") != "1" {
		t.Skip("set TOKENMANAGER_TEST_LARGE_BODIES=1 for full-size multi-image forwarding")
	}
	testImageHistory(t, visionPNG(t, 440), true)
}

func testImageHistory(t *testing.T, url string, large bool) {
	t.Helper()
	chatPart := imageBlock(url)
	responsePart := fmt.Sprintf(`{"type":"input_image","image_url":%q}`, url)
	claudePart := fmt.Sprintf(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":%q}}`, strings.SplitN(url, ",", 2)[1])
	for _, tc := range []struct {
		name, part   string
		count, limit int
	}{
		{"chat", chatPart, 16, 256},
		{"chat", chatPart, 17, 256},
		{"chat", chatPart, 256, 256},
		{"chat", chatPart, 257, 256},
		{"chat", chatPart, 257, 300},
		{"responses", responsePart, 257, 256},
		{"claude", claudePart, 257, 256},
	} {
		if large && (tc.count < 256 || tc.limit != 256) {
			continue
		}
		t.Run(fmt.Sprintf("%s_%d_of_%d", tc.name, tc.count, tc.limit), func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if large && r.ContentLength < 255<<20 {
					t.Errorf("translated history only %d bytes", r.ContentLength)
				}
				var req chatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				n := 0
				for _, m := range req.Messages {
					if m.Role == "user" {
						var parts []userPart
						if err := json.Unmarshal(m.Content, &parts); err != nil {
							t.Error(err)
							return
						}
						for _, part := range parts {
							if part.Image != nil && part.Image.URL == url {
								n++
							}
						}
					}
				}
				if n != tc.count {
					t.Errorf("received %d images, want %d", n, tc.count)
				}
				w.Header().Set("Content-Type", "application/json")
				if n > tc.limit {
					w.WriteHeader(400)
					fmt.Fprintf(w, `{"error":{"code":400,"message":"At most %d image(s) may be provided in one prompt. private sample"}}`, tc.limit)
					return
				}
				io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
			}))
			defer up.Close()
			cat := inferenceCatalogForURL(up.URL)
			cat.dispatch.Targets[0].PolicyJSON = `{"capabilities":{"vision":true},"max_images":16}`
			cat.dispatch.Targets[0].Provider = "vllm"
			cat.dispatch.Targets[0].UpstreamModelID = "DeepSeek-V4.1-Flash-1214"
			meter := &fakeMeter{}
			svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
			if err != nil {
				t.Fatal(err)
			}
			key := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}
			images := strings.TrimSuffix(strings.Repeat(tc.part+",", tc.count-1), ",")
			input := fmt.Sprintf(`[{"role":"user","content":[%s]},{"role":"assistant","content":"ok"},{"role":"user","content":[%s]}]`, images, tc.part)
			body := fmt.Sprintf(`{"model":"logical/chat","max_tokens":8,"stream":%t,"messages":%s}`, tc.count > tc.limit, input)
			serve := svc.ServeChat
			switch tc.name {
			case "responses":
				body = fmt.Sprintf(`{"model":"logical/chat","stream":true,"input":%s}`, input)
				serve = svc.ServeResponses
			case "claude":
				serve = svc.ServeMessage
			}
			if large {
				// Pad an existing history turn to reach exactly 256 MiB on the wire.
				padding := (256 << 20) - len(body)
				body = strings.Replace(body, `"content":"ok"`, `"content":"ok`+strings.Repeat("x", padding)+`"`, 1)
				if len(body) != 256<<20 {
					t.Fatalf("size=%d", len(body))
				}
			}
			req := httptest.NewRequest("POST", "/", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "deepseek-harness/0.2.1")
			w := httptest.NewRecorder()
			serve(w, req, key)
			if calls.Load() != 1 || len(meter.finals) != 1 || len(meter.attempts) != 1 {
				t.Fatalf("dispatches %d, HTTP %d %s", calls.Load(), w.Code, w.Body)
			}
			if tc.count <= tc.limit {
				if w.Code != 200 {
					t.Fatal(w.Code, w.Body)
				}
				return
			}
			result := w.Body.String()
			if w.Code != 400 || !strings.Contains(result, "image_limit_exceeded") || !strings.Contains(result, "256 images") || !strings.Contains(result, "257 images") || strings.Contains(result, "private sample") || w.Header().Get("Retry-After") != "" {
				t.Fatal(w.Code, result)
			}
			if final := meter.finals[0]; final.ErrorCode != "image_limit_exceeded" || final.HTTPStatus != 400 || final.UpstreamStatus == nil || *final.UpstreamStatus != 400 {
				t.Error("backend rejection not recorded correctly")
			}
		})
	}
}

func TestImageRejectionMessages(t *testing.T) {
	for _, tc := range []struct{ body, limit string }{
		{`{"error":{"message":"At most 8 images may be provided. private sample"}}`, "8"},
		{`{"detail":"Maximum number of images per prompt: 37. private sample"}`, "37"},
		{`{"detail":[{"type":"value_error","loc":["body","messages"],"msg":"At most 1 image(s) may be provided in one prompt.","input":"private sample"}]}`, "1"},
		{`{"error":{"code":"image_limit_exceeded","message":"private sample 123"}}`, ""},
	} {
		err := classifyInputRejection(upstreamhttp.StreamingResponse{StatusCode: 422, Body: strings.NewReader(tc.body)})
		e, ok := err.(*upstreamInputError)
		if !ok || e.status != 422 || e.code != "image_limit_exceeded" || strings.Contains(e.message, "private sample") || strings.Contains(e.message, "123") || strings.Contains(e.message, "256") || tc.limit != "" && !strings.Contains(e.message, tc.limit) {
			t.Errorf("unexpected error %#v", err)
		}
	}
}
