package inference

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

func TestInstalledDSHPartialStreamCancellation(t *testing.T) {
	modules := os.Getenv("TOKENMANAGER_DSH_MODULES")
	if modules == "" {
		t.Skip("set TOKENMANAGER_DSH_MODULES to installed DSH modules")
	}
	var calls atomic.Int32
	var finishOnce sync.Once
	stopped, finalized := make(chan struct{}), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if calls.Add(1) != 1 || r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&req) != nil || !req.Stream || req.Model != "physical/model" {
			t.Error("unexpected DSH upstream request")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, wire(`{"id":"fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"partial-fixture"},"finish_reason":null}]}`))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(6 * time.Second):
			t.Error("DSH did not cancel the still-open upstream")
		}
	}))
	defer up.Close()
	meter := &fakeMeter{}
	s, e := NewService(inferenceCatalogForURL(up.URL), scheduler.NewBroker(), Options{Meter: meter})
	if e != nil {
		t.Fatal(e)
	}
	h := server.NewOpenAIHandler(fixtureAuth{}, nil, s)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/fixture/observed" {
			for _, ch := range []chan struct{}{stopped, finalized} {
				select {
				case <-ch:
				case <-r.Context().Done():
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.ServeHTTP(w, r)
		if r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" {
			finishOnce.Do(func() { close(finalized) })
		}
	}))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/dsh_adapter_smoke.mjs", modules, gw.URL)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "NO_PROXY=127.0.0.1,localhost"}
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("installed DSH stream cancellation: %v %s", e, out)
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if calls.Load() != 1 || len(meter.attempts) != 1 || len(meter.finals) != 1 || meter.finals[0].Status != metering.StatusCanceled || meter.finals[0].Usage != nil {
		t.Fatalf("attempts=%d finals=%+v", calls.Load(), meter.finals)
	}
}
