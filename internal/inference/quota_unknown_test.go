package inference

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/quota"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

func TestCanceledUnknownUsageRetainsAdmissionBudgetInBothProtocols(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		t.Run(protocol, func(t *testing.T) {
			entered, upstreamExited := make(chan struct{}), make(chan struct{})
			var calls atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				defer close(upstreamExited)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"id\":\"synthetic\",\"choices\":[{\"delta\":{\"content\":\"synthetic\"}}]}\n\n")
				w.(http.Flusher).Flush()
				close(entered)
				<-r.Context().Done()
			}))
			defer upstream.Close()
			body := `{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"synthetic"}],"stream":true}`
			budget := int64((len(body)+3)/4 + 16)
			meter := &fakeMeter{}
			service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter, Limiter: quota.NewLimiter(&staticQuotaUsage{})})
			if err != nil {
				t.Fatal(err)
			}
			principal := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}, Limits: apikey.Limits{DailyTokenLimit: &budget}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request := httptest.NewRequest(http.MethodPost, "http://localhost/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Anthropic-Version", "2023-06-01")
			serve := func(w http.ResponseWriter, r *http.Request) {
				if protocol == "openai" {
					service.ServeChat(w, r, principal)
				} else {
					service.ServeMessage(w, r, principal)
				}
			}
			done := make(chan struct{})
			go func() { defer close(done); serve(httptest.NewRecorder(), request) }()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("request did not dispatch")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("canceled handler did not finish")
			}
			select {
			case <-upstreamExited:
			case <-time.After(time.Second):
				t.Fatal("upstream did not stop")
			}
			meter.mu.Lock()
			if len(meter.requests) != 1 || meter.requests[0].QuotaReservedTokens != budget || len(meter.finals) != 1 || meter.finals[0].Usage != nil {
				t.Fatal("unknown budget was not preserved independently from usage")
			}
			meter.mu.Unlock()
			second := httptest.NewRecorder()
			next := httptest.NewRequest(http.MethodPost, "http://localhost", strings.NewReader(body))
			next.Header.Set("Content-Type", "application/json")
			next.Header.Set("Anthropic-Version", "2023-06-01")
			serve(second, next)
			if second.Code != http.StatusTooManyRequests || calls.Load() != 1 {
				t.Fatal(fmt.Sprintf("unknown usage bypassed quota: status=%d calls=%d", second.Code, calls.Load()))
			}
		})
	}
}
