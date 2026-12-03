package inference

import (
	"context"
	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var timingPrincipal = apikey.Principal{APIKeyID: "unit", Revision: 1, ModelGrants: []string{"logical-1"}}

const timingStream = `{"model":"logical/chat","messages":[{"role":"user","content":"x"}],"stream":true}`

func TestNonstreamingResponseExcludedFromSchedulerSpeed(t *testing.T) {
	base := time.Now()
	var ms atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ms.Store(2000)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"j","choices":[{"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":20}}`)
	}))
	defer up.Close()
	b := scheduler.NewBroker()
	s, e := NewService(inferenceCatalogForURL(up.URL), b, Options{})
	if e != nil {
		t.Fatal(e)
	}
	s.now = func() time.Time { return base.Add(time.Duration(ms.Load()) * time.Millisecond) }
	w := serveChat(s, timingPrincipal, strings.Replace(timingStream, "true", "false", 1))
	if w.Code != 200 || len(b.Snapshot()) != 1 {
		t.Fatal("setup")
	}
	v := b.Snapshot()[0]
	t.Logf("2 seconds to receive JSON, 20 output tokens, no delay after receipt: scheduler=%g tokens/sec, ttft=%v", v.EWMAOutputTPS, v.EWMATTFT)
	if v.EWMAOutputTPS != 0 || v.EWMATTFT != 0 {
		t.Error("unmeasured generation rate admitted to routing")
	}
}
func TestCallerCancelReleasesWithoutBackendPenalty(t *testing.T) {
	began := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, wire(`{"choices":[{"delta":{"content":"ok"}}]}`))
		w.(http.Flusher).Flush()
		close(began)
		<-r.Context().Done()
	}))
	defer up.Close()
	b := scheduler.NewBroker()
	m := &fakeMeter{}
	s, e := NewService(inferenceCatalogForURL(up.URL), b, Options{Meter: m})
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(timingStream)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() { s.ServeChat(httptest.NewRecorder(), r, timingPrincipal); close(done) }()
	select {
	case <-began:
	case <-ctx.Done():
		t.Fatal("not dispatched")
	}
	cancel()
	<-done
	if len(m.finals) != 1 || len(b.Snapshot()) != 1 {
		t.Fatal("setup")
	}
	v := b.Snapshot()[0]
	t.Logf("caller canceled: final=%s inflight=%d backend penalty=%v", m.finals[0].Status, v.Inflight, v.ErrorPenalty)
	if v.ErrorPenalty != 0 {
		t.Error("caller stop penalized target")
	}
}

type timedChunkReader struct {
	next    int
	current time.Time
	start   time.Time
}

func (r *timedChunkReader) Read(p []byte) (int, error) {
	frames := []string{
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"y\"}}]}\n\n",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n",
	}
	if r.next == len(frames) {
		return 0, io.EOF
	}
	r.current = r.start.Add(time.Duration([]int{1, 4, 5, 10}[r.next]) * time.Second)
	frame := frames[r.next]
	r.next++
	return copy(p, frame), nil
}
func TestStreamTimingIgnoresMetadataAndTrailer(t *testing.T) {
	r := &timedChunkReader{start: time.Unix(100, 0)}
	obs, err := forwardChatSSE(httptest.NewRecorder(), r, false, "unit", func() time.Time { return r.current })
	if err != nil || !obs.Completed {
		t.Fatalf("forward failed: %v", err)
	}
	t.Logf("role_at=1s first_content_at=4s last_content_at=5s done_at=10s recorded_first=%v", obs.FirstTokenAt.Sub(r.start))
	if !obs.LastTokenAt.Equal(r.start.Add(5*time.Second)) || !obs.FirstTokenAt.Equal(r.start.Add(4*time.Second)) {
		t.Error("metadata counted as first generated token")
	}
}
