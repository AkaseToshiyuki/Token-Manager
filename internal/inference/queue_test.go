package inference

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

type queueAuth struct{ revoked atomic.Bool }

func (a *queueAuth) Authenticate(ctx context.Context, raw []byte) (apikey.Principal, error) {
	if a.revoked.Load() {
		return apikey.Principal{}, apikey.ErrInvalidAPIKey
	}
	p, e := (fixtureAuth{}).Authenticate(ctx, raw)
	one := int64(1)
	p.Limits.MaxConcurrency = &one
	p.AuthenticatedAt = 1
	return p, e
}

func TestQueueStreamingHTTP(t *testing.T) {
	for _, tc := range []struct{ path, done, mode string }{
		{"/v1/chat/completions", "[DONE]", "resume"},
		{"/v1/responses", "response.completed", "resume"},
		{"/v1/messages", "message_stop", "resume"},
		{"/v1/responses", "queue_access_changed", "revoke"},
		{"/v1/messages", "queue_access_changed", "revoke"},
		{"/v1/chat/completions", "queue_timeout", "timeout"},
		{"/v1/chat/completions", "[DONE]", "heartbeat"},
	} {
		t.Run(tc.path+"/"+tc.mode, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, wire(`{"id":"x","choices":[{"index":0,"delta":{"role":"assistant","content":"synthetic-result"},"finish_reason":"stop"}]}`, `{"id":"x","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":2}}`, "[DONE]"))
			}))
			defer upstream.Close()
			b := scheduler.NewBroker()
			p := scheduler.DefaultQueuePolicy()
			p.HeartbeatSeconds = 1
			b.ApplyQueueLimits(1, 10, 100000, p)
			cat := inferenceCatalogForURL(upstream.URL)
			cat.dispatch.Targets[0].MaxConcurrency = 2
			meter := &fakeMeter{}
			svc, e := NewService(cat, b, Options{Meter: meter})
			if e != nil {
				t.Fatal(e)
			}
			if tc.mode == "timeout" {
				svc.requestTimeout = 150 * time.Millisecond
			}
			a := &queueAuth{}
			var handler http.Handler = server.NewOpenAIHandler(a, nil, svc)
			if tc.path == "/v1/messages" {
				handler = server.NewAnthropicHandler(a, nil, svc)
			}
			gw := httptest.NewServer(handler)
			defer gw.Close()
			held, err := b.AcquireForKey(context.Background(), schedulerCandidates(cat.dispatch), 1, 0, "key-1")
			if err != nil {
				t.Fatal(err)
			}
			defer held.Release()
			body := `{"model":"logical/chat","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"x"}]}`
			if tc.path == "/v1/responses" {
				body = `{"model":"logical/chat","input":"x","stream":true}`
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			send := func(method, path, payload string) *http.Response {
				req, _ := http.NewRequestWithContext(ctx, method, gw.URL+path, strings.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				if tc.mode != "heartbeat" {
					req.Header.Set("X-TokenManager-Queue", "status")
				}
				if tc.path == "/v1/messages" {
					req.Header.Set("x-api-key", "fixture")
					req.Header.Set("anthropic-version", "2023-06-01")
				} else {
					req.Header.Set("Authorization", "Bearer fixture")
				}
				r, e := gw.Client().Do(req)
				if e != nil {
					t.Fatal(e)
				}
				if r.StatusCode != 200 {
					r.Body.Close()
					t.Fatal("unexpected HTTP status", r.StatusCode)
				}
				return r
			}
			resp := send("POST", tc.path, body)
			defer resp.Body.Close()
			reader := bufio.NewReader(resp.Body)
			line, e := reader.ReadString('\n')
			if e != nil || !strings.HasPrefix(line, ": ") || calls.Load() != 0 || len(svc.Inflight().Snapshot()) != 0 {
				t.Fatalf("unexpected wait %q %v", line, e)
			}
			status := send("GET", "/v1/queue", "")
			var snapshot struct{ Items []scheduler.QueueStatus }
			e = json.NewDecoder(status.Body).Decode(&snapshot)
			status.Body.Close()
			if e != nil || len(snapshot.Items) != 1 || snapshot.Items[0].Reason != "key_concurrency" || snapshot.Items[0].Position != 1 {
				t.Fatal(snapshot, e)
			}
			if tc.mode == "heartbeat" {
				if strings.TrimSpace(line) != ": keep-alive" {
					t.Fatal("unexpected heartbeat")
				}
			} else if !strings.Contains(line, snapshot.Items[0].Ticket) || strings.Contains(line, "key-1") {
				t.Fatal("ticket or privacy")
			}
			if tc.mode == "revoke" {
				a.revoked.Store(true)
			}
			if tc.mode != "timeout" {
				held.Release()
			}
			raw, e := io.ReadAll(reader)
			if e != nil || !strings.Contains(string(raw), tc.done) {
				t.Fatalf("bad SSE %q %v", raw, e)
			}
			meter.mu.Lock()
			defer meter.mu.Unlock()
			if len(meter.finals) != 1 || b.QueueSnapshot().Waiting != 0 {
				t.Fatal("leaked wait or missing finalization")
			}
			final := meter.finals[0]
			if tc.mode == "revoke" || tc.mode == "timeout" {
				if calls.Load() != 0 || final.Usage != nil || final.ErrorCode != tc.done || len(meter.attempts) != 0 {
					t.Fatal("blocked request reached upstream or metering")
				}
			} else if calls.Load() != 1 || !strings.Contains(string(raw), "synthetic-result") || final.Usage == nil || final.Usage.OutputTokens != 2 || final.Usage.InputTokens != 7 || len(meter.attempts) != 1 {
				t.Fatal("unexpected usage or dispatch count")
			}
		})
	}
}
