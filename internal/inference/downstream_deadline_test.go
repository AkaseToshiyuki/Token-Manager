package inference

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/quota"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

func TestSlowResponseClientReleasesInferenceCapacity(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", protocol, stream), func(t *testing.T) {
				var upstreamCalls atomic.Int64
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if upstreamCalls.Add(1) > 1 {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, integrityJSON)
						return
					}
					if !stream {
						w.Header().Set("Content-Type", "application/json")
						_, _ = fmt.Fprintf(w, `{"id":"synthetic-large","choices":[{"message":{"role":"assistant","content":"%s"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, strings.Repeat("x", 8<<20))
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					// Establish trusted usage before downstream backpressure.
					_, _ = io.WriteString(w, "data: {\"id\":\"synthetic-large\",\"choices\":[{\"delta\":{\"role\":\"assistant\"}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":0}}\n\n")
					for range 32 {
						if _, err := fmt.Fprintf(w, "data: {\"id\":\"synthetic-large\",\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", strings.Repeat("x", 256<<10)); err != nil {
							return
						}
					}
					_, _ = io.WriteString(w, "data: {\"id\":\"synthetic-large\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n")
				}))
				defer upstream.Close()
				broker, meter := scheduler.NewBroker(), &fakeMeter{}
				limiter := quota.NewLimiter(&staticQuotaUsage{})
				service, err := NewService(inferenceCatalogForURL(upstream.URL), broker, Options{Meter: meter, Limiter: limiter})
				if err != nil {
					t.Fatal(err)
				}
				one := int64(1)
				principal := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}, Limits: apikey.Limits{MaxConcurrency: &one}}
				finished := make(chan struct{}, 2)
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer func() { finished <- struct{}{} }()
					if protocol == "openai" {
						service.ServeChat(w, r, principal)
					} else {
						service.ServeMessage(w, r, principal)
					}
				})
				logger := slog.New(slog.NewTextHandler(io.Discard, nil))
				listener, err := server.New(server.Options{
					Name: "inference-test", Address: "127.0.0.1:0", Logger: logger,
					Handler:     server.RequestMiddleware(protocol, logger, handler),
					ReadTimeout: time.Second, WriteIdleTimeout: 100 * time.Millisecond,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := listener.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				connection, err := net.Dial("tcp", listener.Address())
				if err != nil {
					t.Fatal(err)
				}
				defer connection.Close()
				if tcp, ok := connection.(*net.TCPConn); ok {
					_ = tcp.SetReadBuffer(1024)
				}
				body := fmt.Sprintf(`{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}],"stream":%v}`, stream)
				_, err = fmt.Fprintf(connection, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
				if err != nil {
					t.Fatal(err)
				}
				// Do not read or close the socket: only the server deadline can
				// release a handler blocked by this client's receive backpressure.
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Fatal("slow client retained inference capacity")
				}
				if upstreamCalls.Load() != 1 {
					t.Fatal("request never reached the upstream")
				}
				for _, target := range broker.Snapshot() {
					if target.Inflight != 0 {
						t.Fatalf("target lease was not released: %+v", target)
					}
				}
				meter.mu.Lock()
				if len(meter.finals) != 1 || (meter.finals[0].Status != metering.StatusFailed && meter.finals[0].Status != metering.StatusCanceled) || meter.finals[0].Usage == nil || meter.finals[0].Usage.InputTokens != 5 {
					t.Errorf("failed write lost trusted usage: %+v", meter.finals)
				}
				meter.mu.Unlock()
				body = strings.Replace(body, `"stream":true`, `"stream":false`, 1)
				request, _ := http.NewRequest(http.MethodPost, "http://"+listener.Address(), strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				client := &http.Client{Timeout: 2 * time.Second}
				response, err := client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
				if response.StatusCode != http.StatusOK || upstreamCalls.Load() != 2 {
					t.Fatalf("next ordinary request could not reuse Key/target capacity: %d, calls=%d", response.StatusCode, upstreamCalls.Load())
				}
			})
		}
	}
}

func TestSlowInferenceBodyExitsBeforeCatalogAndQuota(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		t.Run(protocol, func(t *testing.T) {
			fake := &fakeInferenceCatalog{}
			usage := &staticQuotaUsage{}
			service, err := NewService(fake, scheduler.NewBroker(), Options{Limiter: quota.NewLimiter(usage)})
			if err != nil {
				t.Fatal(err)
			}
			finished := make(chan struct{}, 1)
			listener, err := server.New(server.Options{
				Name: protocol, Address: "127.0.0.1:0", ReadTimeout: 80 * time.Millisecond,
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer func() { finished <- struct{}{} }()
					principal := apikey.Principal{APIKeyID: "key-1"}
					if protocol == "openai" {
						service.ServeChat(w, r, principal)
					} else {
						service.ServeMessage(w, r, principal)
					}
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := listener.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			connection, err := net.Dial("tcp", listener.Address())
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			_, _ = io.WriteString(connection, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: 128\r\n\r\n{")
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Fatal("slow body did not exit")
			}
			if fake.dispatchCalls != 0 || fake.callback != 0 || usage.calls.Load() != 0 {
				t.Fatal("incomplete body reached dispatch or quota admission")
			}
		})
	}
}
