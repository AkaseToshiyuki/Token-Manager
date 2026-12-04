package inference

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

func visionPNG(t *testing.T, size int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	_, _ = rand.New(rand.NewSource(1)).Read(img.Pix)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func imageBlock(url string) string {
	return fmt.Sprintf(`{"type":"image_url","image_url":{"url":%q,"detail":"auto"}}`, url)
}
func imageHistory(content string) string {
	return fmt.Sprintf(`{"model":"logical/chat","stream":true,"max_tokens":8,"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"read_image","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"ok"},{"role":"user","content":[{"type":"text","text":"image"},%s]},{"role":"user","content":"continue"}]}`, content)
}

func TestChatImageToolReplayRoutesAndMetersStream(t *testing.T) {
	url := visionPNG(t, 560)
	body := imageHistory(imageBlock(url))
	if len(body) <= maximumChatRequestBytes {
		t.Fatal("fixture must exercise the image transport limit")
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c chatRequest
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Error(err)
			return
		}
		var parts []userPart
		if len(c.Messages) != 4 || json.Unmarshal(c.Messages[2].Content, &parts) != nil || len(parts) != 2 || parts[1].Image == nil || parts[1].Image.URL != url || parts[1].Image.Detail != "auto" || c.Model != "physical/model" {
			t.Error("tool history or inline image changed in transit")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":467,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	cat := inferenceCatalogForURL(up.URL)
	target := cat.dispatch.Targets[0]
	target.MetadataJSON = `{"capabilities":{"vision":{"state":"supported"}}}`
	textOnly := target
	textOnly.BackendID = "other"
	textOnly.PhysicalModelID = "text-only"
	textOnly.PolicyJSON = `{"capabilities":{"vision":false}}`
	cat.dispatch.Targets = append(cat.dispatch.Targets[:0], textOnly, target)
	meter := &fakeMeter{}
	svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	key := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}
	res := serveChat(svc, key, body)
	if res.Code != 200 || !strings.Contains(res.Body.String(), "[DONE]") {
		t.Fatalf("image stream status %d", res.Code)
	}
	if len(meter.requests) != 1 || len(meter.attempts) != 1 || meter.attempts[0].PhysicalModelID != "physical-1" || len(meter.finals) != 1 || meter.finals[0].Usage == nil || meter.finals[0].Usage.InputTokens != 467 || meter.finals[0].Usage.OutputTokens != 1 {
		t.Fatal("incorrect target or image token accounting")
	}
	reserved := meter.requests[0].QuotaReservedTokens
	if reserved < 35*35 || reserved > 2000 {
		t.Fatalf("image token estimate %d", reserved)
	}
	cat.dispatch.Targets = cat.dispatch.Targets[:1]
	res = serveChat(svc, key, body)
	if res.Code != 400 || !strings.Contains(res.Body.String(), "vision_unavailable") || len(meter.attempts) != 1 {
		t.Fatalf("unavailable target status %d", res.Code)
	}
}

func TestImageContentAndTextBudgets(t *testing.T) {
	url := visionPNG(t, 16)
	part := imageBlock(url)
	for _, body := range []string{
		imageHistory(imageBlock("https://example.invalid/a.png")),
		imageHistory(imageBlock(strings.Replace(url, "image/png", "image/jpeg", 1))),
		imageHistory(imageBlock(url + "!!!!")),
		imageHistory(strings.Join(makeRepeatedParts(part, maximumChatImages+1), ",")),
		strings.Replace(imageHistory(part), `"type":"text","text":"image"`, `"type":"text","text":"`+strings.Repeat("x", maximumChatRequestBytes)+`"`, 1),
		strings.Replace(imageHistory(part), `"role":"user","content":[`, `"role":"system","content":[`, 1),
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if _, _, _, err := readChatRequest(r); err == nil {
			t.Fatal("unexpected acceptance of invalid image request")
		}
	}
}

func makeRepeatedParts(part string, count int) []string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = part
	}
	return parts
}
