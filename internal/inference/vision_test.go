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

func TestChatVideoURLPreservesMixedHistoryAndRejectsInvalidMedia(t *testing.T) {
	raw := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp41")
	video := "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(raw)
	block := func(url string) string { return fmt.Sprintf(`{"type":"video_url","video_url":{"url":%q}}`, url) }
	image := imageBlock(visionPNG(t, 16))
	body := imageHistory(block(video) + "," + image)
	parse := func(body string) (chatRequest, error) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		v, _, _, err := readChatRequest(r)
		return v, err
	}
	v, err := parse(body)
	if err != nil || v.media.imageCount != 1 || v.media.videos != 1 {
		t.Fatal("mixed request", err)
	}
	out, err := rewriteChatUpstreamRequest(v, "physical")
	if err != nil || !bytes.Contains(out, []byte(block(video)+","+image)) {
		t.Fatal("content order or payload changed")
	}
	for _, bad := range []string{"https://example.invalid/video.mp4", strings.Replace(video, "video/mp4", "video/webm", 1), video + "!", "data:video/mp4;base64,bm90YW5tcDQ="} {
		if _, err := parse(imageHistory(block(bad))); err == nil {
			t.Fatal("accepted invalid video")
		}
	}
}

func TestAdapterUserImageOrderAndCapability(t *testing.T) {
	url := visionPNG(t, 560)
	before := `{"type":"text","text":"before"}`
	after := `{"type":"text","text":"after"}`
	body := fmt.Sprintf(`{"model":"m","max_tokens":32,"messages":[{"role":"user","content":[%s,{"type":"image","source":{"type":"base64","media_type":"image/png","data":%q}},%s]}]}`, before, strings.SplitN(url, ",", 2)[1], after)
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	msg, _, _, err := readClaudeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	body = fmt.Sprintf(`{"model":"m","reasoning":{"effort":"medium"},"input":[{"role":"user","content":[{"type":"input_text","text":"before"},{"type":"input_image","image_url":%q},{"type":"input_text","text":"after"}]}]}`, url)
	resp, _, err := translateResponses([]byte(body))
	if err != nil || resp.ReasoningEffort != "medium" {
		t.Fatal(err)
	}
	for _, chat := range []chatRequest{resp, msg.translated} {
		var parts []userPart
		if chat.media.imageCount != 1 || json.Unmarshal(chat.Messages[0].Content, &parts) != nil || len(parts) != 3 || *parts[0].Text != "before" || parts[1].Image.URL != url || *parts[2].Text != "after" {
			t.Fatal("image or order lost")
		}
	}
}

func TestToolImageFollowupAdapters(t *testing.T) {
	url := visionPNG(t, 1)
	body := fmt.Sprintf(`{"model":"m","max_tokens":32,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"read","input":{}},{"type":"tool_use","id":"b","name":"read","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":%q}}]},{"type":"tool_result","tool_use_id":"b","content":"ok"}]}]}`, strings.SplitN(url, ",", 2)[1])
	req := httptest.NewRequest("POST", "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	m, _, _, err := readClaudeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"model":"m","input":[{"type":"function_call","call_id":"a","name":"read","arguments":"{}"},{"type":"function_call","call_id":"b","name":"read","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":[{"type":"input_image","image_url":%q}]},{"type":"function_call_output","call_id":"b","output":"ok"}]}`, url)
	r, _, err := translateResponses([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []chatRequest{m.translated, r} {
		if len(c.Messages) != 4 || c.Messages[1].ToolCallID != "a" || c.Messages[2].ToolCallID != "b" || c.Messages[3].Role != "user" || !strings.Contains(string(c.Messages[3].Content), url) || c.media.imageCount != 1 {
			t.Fatal("lost parallel tool correlation or attachment")
		}
	}
}
