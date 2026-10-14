package inference

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
)

type delayedFinalMeter struct {
	fakeMeter
	delay time.Duration
}

func (meter *delayedFinalMeter) Finalize(ctx context.Context, input metering.FinalizeInput) error {
	time.Sleep(meter.delay)
	return meter.fakeMeter.Finalize(ctx, input)
}

func responseDeadlineListener(t *testing.T, service *Service, protocol string, idle time.Duration) *server.Listener {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := apikey.Principal{ModelGrants: []string{"logical-1"}}
		if protocol == "openai" {
			service.ServeChat(w, r, principal)
		} else {
			service.ServeMessage(w, r, principal)
		}
	})
	listener, err := server.New(server.Options{
		Name: protocol, Address: "127.0.0.1:0", Logger: logger,
		ReadTimeout: time.Second, WriteIdleTimeout: idle,
		Handler: server.RequestMiddleware(protocol, logger, handler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func TestOperationTimeoutStillSendsStructuredError(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		t.Run(protocol, func(t *testing.T) {
			fake, broker := inferenceCatalogForURL("http://127.0.0.1:1"), scheduler.NewBroker()
			lease, err := broker.Acquire(context.Background(), schedulerCandidates(fake.dispatch), 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			service, err := NewService(fake, broker, Options{})
			if err != nil {
				t.Fatal(err)
			}
			service.requestTimeout = 70 * time.Millisecond
			listener := responseDeadlineListener(t, service, protocol, time.Second)
			request, _ := http.NewRequest(http.MethodPost, "http://"+listener.Address(), strings.NewReader(`{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}]}`))
			request.Header.Set("Content-Type", "application/json")
			response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
			if err != nil {
				t.Fatalf("healthy client lost structured timeout response: %v", err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != http.StatusGatewayTimeout || !strings.Contains(string(body), `"error"`) {
				t.Fatalf("timeout response: status=%d body=%q err=%v", response.StatusCode, body, err)
			}
		})
	}
}

func TestDelayedMeteringDoesNotTruncateHealthyResponse(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		for _, stream := range []bool{false, true} {
			t.Run(protocol+"/stream="+map[bool]string{false: "false", true: "true"}[stream], func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = io.WriteString(w, "data: {\"id\":\"synthetic\",\"choices\":[{\"delta\":{\"content\":\"synthetic\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, strings.Replace(integrityJSON, `"content":"ok"`, `"content":"synthetic"`, 1))
					}
				}))
				defer upstream.Close()
				meter := &delayedFinalMeter{delay: 120 * time.Millisecond}
				service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter})
				if err != nil {
					t.Fatal(err)
				}
				listener := responseDeadlineListener(t, service, protocol, 30*time.Millisecond)
				body := `{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}],"stream":` + map[bool]string{false: "false", true: "true"}[stream] + `}`
				request, _ := http.NewRequest(http.MethodPost, "http://"+listener.Address(), strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
				if err != nil {
					t.Fatalf("healthy client lost response during metering: %v", err)
				}
				defer response.Body.Close()
				payload, err := io.ReadAll(response.Body)
				if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(payload), "synthetic") {
					t.Fatalf("healthy response truncated: status=%d err=%v", response.StatusCode, err)
				}
			})
		}
	}
}
