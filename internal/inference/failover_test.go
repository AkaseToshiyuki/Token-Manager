package inference

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

const roleFrame = `{"id":"discard-me","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`
const replayHistory = `{"model":"logical/chat","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`

func failoverFixture(t *testing.T, first, other http.HandlerFunc) (*Service, *fakeMeter, *dualBackendCatalog) {
	t.Helper()
	a, b := httptest.NewServer(first), httptest.NewServer(other)
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	c := &dualBackendCatalog{}
	c.dispatch = inferenceCatalogForURL(a.URL).dispatch
	alt := c.dispatch.Targets[0]
	alt.BaseURL = b.URL
	alt.BackendID = "backend-2"
	alt.PhysicalModelID = "physical-2"
	alt.UpstreamModelID = "alternate"
	c.dispatch.Targets = append(c.dispatch.Targets, alt)
	meter := &fakeMeter{}
	svc, err := NewService(c, scheduler.NewBroker(), Options{Meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	return svc, meter, c
}

func alternateOK(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "alternate" || len(req.Messages) != 3 || string(req.Messages[0].Content) != `"a"` || string(req.Messages[2].Content) != `"c"` {
			t.Error("missing replay history or wrong physical model")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sseChatResponse())
	}
}

func TestFailoverStreamProtocols(t *testing.T) {
	for _, tc := range []struct{ path, done string }{
		{"/v1/chat/completions", "[DONE]"}, {"/v1/messages", "message_stop"}, {"/v1/responses", "response.completed"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			svc, meter, _ := failoverFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, wire(roleFrame))
			}, alternateOK(t))
			key := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}
			for turn := 0; turn < 2; turn++ {
				body := replayHistory
				serve := svc.ServeChat
				if tc.path == "/v1/messages" {
					serve = svc.ServeMessage
				}
				if tc.path == "/v1/responses" {
					serve = svc.ServeResponses
					body = strings.Replace(strings.Replace(body, "messages", "input", 1), "max_tokens", "max_output_tokens", 1)
				}
				req := httptest.NewRequest("POST", tc.path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Session-ID", "same-session")
				w := httptest.NewRecorder()
				serve(w, req, key)
				events := svc.Inflight().Failovers(time.Now())
				if len(events) != 1 || events[0].State != "succeeded" || events[0].To != "backend-2" || events[0].From == "" {
					t.Fatal(events)
				}
				out := w.Body.String()
				if w.Code != 200 || strings.Contains(out, "discard-me") || !strings.Contains(out, tc.done) || strings.Contains(out, "response.failed") || len(meter.attempts) != turn+2 {
					t.Fatalf("turn=%d status=%d attempts=%d invalid stream or binding", turn, w.Code, len(meter.attempts))
				}
				if tc.path == "/v1/messages" && strings.Count(out, "event: message_start\n") != 1 || tc.path == "/v1/responses" && strings.Count(out, "event: response.created\n") != 1 {
					t.Fatal("duplicate preamble")
				}
			}
			if len(meter.requests) != 2 || len(meter.finals) != 2 || meter.attempts[0].BackendID != "backend-1" || meter.attempts[1].Previous == nil || meter.attempts[2].BackendID != "backend-2" {
				t.Fatal("attempts or settlement")
			}
			for _, f := range meter.finals {
				if f.Status != metering.StatusSucceeded || f.Usage == nil || f.Usage.InputTokens != 5 || f.Usage.OutputTokens != 2 {
					t.Fatal("usage")
				}
			}
			assertInflightEmpty(t, svc)
		})
	}
}

func TestFailoverBoundaries(t *testing.T) {
	for _, mode := range []string{"header-drop", "empty", "done-only", "429", "both-fail", "both-empty", "400", "partial", "tool", "reasoning", "usage", "malformed", "same-backend", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			svc, meter, c := failoverFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch mode {
				case "header-drop":
					conn, _, _ := w.(http.Hijacker).Hijack()
					conn.Close()
				case "empty":
					w.WriteHeader(200)
				case "done-only":
					io.WriteString(w, wire(roleFrame, "[DONE]"))
				case "429":
					w.WriteHeader(429)
				case "both-fail", "both-empty", "same-backend":
					w.WriteHeader(503)
				case "400":
					w.WriteHeader(400)
				case "partial":
					io.WriteString(w, wire(roleFrame, `{"id":"discard-me","choices":[{"index":0,"delta":{"content":"x"}}]}`))
				case "tool":
					io.WriteString(w, wire(roleFrame, `{"id":"discard-me","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call1","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`))
				case "reasoning":
					io.WriteString(w, wire(roleFrame, `{"id":"discard-me","choices":[{"index":0,"delta":{"reasoning_content":"x"}}]}`))
				case "usage":
					io.WriteString(w, wire(`{"id":"discard-me","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
				case "malformed":
					io.WriteString(w, wire("{"))
				}
			}, func(w http.ResponseWriter, r *http.Request) {
				if mode == "both-empty" {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, wire(roleFrame))
					return
				}
				if mode == "both-fail" {
					w.WriteHeader(503)
					return
				}
				alternateOK(t)(w, r)
			})
			if mode == "same-backend" {
				c.dispatch.Targets[1].BackendID = "backend-1"
			}
			if mode == "timeout" {
				svc.dial = timeoutOnce()
			}
			w := serveChat(svc, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}, replayHistory)
			wantSuccess := mode == "header-drop" || mode == "empty" || mode == "done-only" || mode == "429" || mode == "timeout"
			attempts := 1
			if wantSuccess || mode == "both-fail" || mode == "both-empty" {
				attempts = 2
			}
			if len(meter.attempts) != attempts || len(meter.finals) != 1 || strings.Contains(w.Body.String(), "[DONE]") != wantSuccess {
				t.Fatalf("status %d attempts %d, expected %d", w.Code, len(meter.attempts), attempts)
			}
			if mode == "both-empty" && (w.Code != 502 || strings.Contains(w.Body.String(), "discard-me")) {
				t.Fatal("alternate leaked metadata")
			}
			if mode == "tool" && strings.Count(w.Body.String(), "call1") != 1 {
				t.Fatal("tool delivery")
			}
			if mode == "timeout" && meter.attempts[1].Previous.ErrorCode != "upstream_timeout" {
				t.Fatal("timeout attribution")
			}
		})
	}
}

func timeoutOnce() func(context.Context, string, string) (net.Conn, error) {
	var calls atomic.Int32
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if calls.Add(1) == 1 {
			return nil, context.DeadlineExceeded
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
}

func TestFailoverWait(t *testing.T) {
	for _, mode := range []string{"resume", "revoked", "timeout", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			svc, meter, c := failoverFixture(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, alternateOK(t))
			if mode == "timeout" {
				svc.requestTimeout = 250 * time.Millisecond
			}
			held, err := svc.broker.AcquireForKey(t.Context(), schedulerCandidates(c.dispatch)[1:], 1, 0, "holder")
			if err != nil {
				t.Fatal(err)
			}
			defer held.Release()
			auth := &queueAuth{}
			gw := httptest.NewServer(server.NewOpenAIHandler(auth, nil, svc))
			defer gw.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "POST", gw.URL+"/v1/chat/completions", strings.NewReader(replayHistory))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer fixture")
			req.Header.Set("X-TokenManager-Queue", "status")
			resp, err := gw.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			reader := bufio.NewReader(resp.Body)
			line, err := reader.ReadString('\n')
			if err != nil || !strings.HasPrefix(line, ": tm_queue ") || len(svc.broker.Waiters()) != 1 {
				t.Fatal("missing alternate queue")
			}
			assertInflightEmpty(t, svc)
			if events := svc.Inflight().Failovers(time.Now()); len(events) != 1 || events[0].State != "waiting" || events[0].To != "" {
				t.Fatal(events)
			}
			switch mode {
			case "resume":
				held.Release()
			case "revoked":
				auth.revoked.Store(true)
				held.Release()
			case "cancel":
				cancel()
			}
			body, err := io.ReadAll(reader)
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			gw.Close()
			events := svc.Inflight().Failovers(time.Now())
			if len(events) != 1 || events[0].State != map[string]string{"resume": "succeeded", "cancel": "canceled", "timeout": "failed", "revoked": "failed"}[mode] || len(svc.Inflight().Failovers(time.Now().Add(time.Minute))) != 0 {
				t.Fatal(events)
			}
			want := map[string]string{"resume": "[DONE]", "revoked": "queue_access_changed", "timeout": "queue_timeout"}[mode]
			if !strings.Contains(string(body), want) || len(svc.broker.Waiters()) != 0 || len(meter.requests) != 1 || len(meter.finals) != 1 {
				t.Fatal("alternate queue lifecycle")
			}
			if mode == "resume" {
				if len(meter.attempts) != 2 || meter.finals[0].Usage == nil {
					t.Fatal("missing alternate")
				}
			} else if len(meter.attempts) != 1 || meter.finals[0].Usage != nil || strings.Contains(string(body), "[DONE]") {
				t.Fatal("attempt or usage while waiting")
			}
			final := meter.finals[0]
			if mode == "resume" {
				if final.Previous != nil {
					t.Fatal("already persisted failure duplicated")
				}
			} else if prev := final.Previous; prev == nil || prev.ID != final.AttemptID || prev.ErrorCode != "upstream_error" || prev.UpstreamStatus == nil || *prev.UpstreamStatus != 503 || prev.CompletedAt.After(final.CompletedAt) {
				t.Fatalf("lost primary failure: %+v", prev)
			}
			assertInflightEmpty(t, svc)
		})
	}
}

func TestFailoverOpeningLimits(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		count      int
		empty      bool
	}{
		{"only-metadata", wire(roleFrame), 0, true},
		{"normal", wire(roleFrame, `{"choices":[{"delta":{"content":"x"}}]}`, "[DONE]"), 3, false},
		{"event-cap", strings.Repeat(wire(roleFrame), maxOpeningEvents+1), maxOpeningEvents + 1, false},
		{"byte-cap", wire(strings.Replace(roleFrame, "discard-me", strings.Repeat("x", maxOpeningBytes), 1)), 1, false},
		{"progress", strings.Split(usageDeltas, "\n\n")[0] + "\n\n", 0, true},
		{"usage-summary", usageSummary, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got int
			err := readDataEvents(failoverStream{Reader: strings.NewReader(tc.body), continuousUsage: true}, func(data []byte) error {
				if tc.name == "normal" && got == 0 && string(data) != roleFrame {
					t.Error("reordered opening")
				}
				got++
				return nil
			})
			if got != tc.count || tc.empty && !errors.Is(err, errEmptyUpstream) || !tc.empty && err != nil {
				t.Fatalf("got %d, err=%v", got, err)
			}
		})
	}
}

func TestFailoverOnContinuation(t *testing.T) {
	for _, reason := range []string{"unavailable", "selection-rule"} {
		t.Run(reason, func(t *testing.T) {
			svc, meter, c := failoverFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, sseChatResponse())
			}, alternateOK(t))
			key := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}
			expected := 0
			for turn := 0; turn < 3; turn++ {
				if turn == 1 {
					if reason == "unavailable" {
						c.dispatch.Targets = c.dispatch.Targets[1:]
						expected = 1
					} else {
						c.dispatch.Rules = []catalog.RouteRule{{TargetIDs: []string{"physical-2"}}}
					}
				}
				req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(replayHistory))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Session-ID", "same-session")
				w := httptest.NewRecorder()
				svc.ServeChat(w, req, key)
				events := svc.Inflight().Failovers(time.Now())
				if w.Code != 200 || len(meter.attempts) != turn+1 || len(events) != expected {
					t.Fatalf("turn %d: %d, %+v", turn, w.Code, events)
				}
				if expected == 1 && (events[0].From != "backend-1" || events[0].To != "backend-2" || events[0].State != "succeeded") {
					t.Fatal(events)
				}
			}
		})
	}
}

func TestChatDoneOnlyAndEmptyCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantCode   int
	}{
		{"marker only", usageDone, 502},
		{"marker after heartbeat", ": keepalive\n\n" + usageDone, 502},
		{"empty completion", wire(`{"id":"x","choices":[{"delta":{},"finish_reason":"stop"}]}`, "[DONE]"), 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, meter, cat := failoverFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.body)
			}, alternateOK(t))
			cat.dispatch.Targets = cat.dispatch.Targets[:1]
			w := serveChat(svc, timingPrincipal, replayHistory)
			if w.Code != tc.wantCode || strings.Contains(w.Body.String(), "[DONE]") != (tc.wantCode == 200) || len(meter.finals) != 1 || (meter.finals[0].Status == metering.StatusSucceeded) != (tc.wantCode == 200) || meter.finals[0].FirstTokenAt != nil {
				t.Fatalf("HTTP %d, unexpected completion", w.Code)
			}
		})
	}
}

func TestDoneReleasesCapacityBeforeHTTPEOF(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses"} {
		t.Run(path, func(t *testing.T) {
			release := make(chan struct{})
			svc, meter, _ := failoverFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, sseChatResponse())
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}, alternateOK(t))
			defer close(release)
			svc.requestTimeout = 2 * time.Second
			body, serve, terminal := replayHistory, svc.ServeChat, "[DONE]"
			switch path {
			case "/v1/messages":
				serve, terminal = svc.ServeMessage, "message_stop"
			case "/v1/responses":
				serve, terminal = svc.ServeResponses, "response.completed"
				body = strings.Replace(strings.Replace(body, "messages", "input", 1), "max_tokens", "max_output_tokens", 1)
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			serve(w, req, timingPrincipal)
			if !strings.Contains(w.Body.String(), terminal) || len(meter.finals) != 1 || meter.finals[0].Status != metering.StatusSucceeded || meter.finals[0].Usage == nil || meter.finals[0].Usage.OutputTokens != 2 {
				t.Fatalf("stream did not settle at terminal event, HTTP %d", w.Code)
			}
			assertInflightEmpty(t, svc)
			for _, v := range svc.broker.Snapshot() {
				if v.Inflight != 0 {
					t.Fatal("capacity still held")
				}
			}
		})
	}
}
