package inference

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type fakeMeter struct {
	mu         sync.Mutex
	beginErr   error
	attemptErr error
	finalErr   error
	requests   []metering.BeginRequestInput
	attempts   []metering.BeginAttemptInput
	finals     []metering.FinalizeInput
}

func (fake *fakeMeter) BeginRequest(_ context.Context, input metering.BeginRequestInput) (metering.Request, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.requests = append(fake.requests, input)
	if fake.beginErr != nil {
		return metering.Request{}, fake.beginErr
	}
	return metering.Request{ID: "lr-metered"}, nil
}

func (fake *fakeMeter) BeginAttempt(_ context.Context, input metering.BeginAttemptInput) (metering.Attempt, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.attempts = append(fake.attempts, input)
	if fake.attemptErr != nil {
		return metering.Attempt{}, fake.attemptErr
	}
	return metering.Attempt{ID: "ba-metered", AttemptIndex: 1}, nil
}

func (*fakeMeter) MarkFirstToken(context.Context, string, string, time.Time) error { return nil }

func (fake *fakeMeter) Finalize(_ context.Context, input metering.FinalizeInput) error {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.finals = append(fake.finals, input)
	return fake.finalErr
}

func TestServicePersistsSuccessfulExactOpenAIUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(response, `{"id":"x","model":"physical","choices":[{"message":{"role":"assistant","content":"hello"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)
	}))
	defer upstream.Close()
	meter := &fakeMeter{}
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	principal := apikey.Principal{APIKeyID: "key-1", Revision: 4, Priority: 2, ModelGrants: []string{"logical-1"}}
	response := serveChat(service, principal, `{"model":"logical/chat","messages":[{"role":"user","content":"private-prompt"}]}`)
	if response.Code != http.StatusOK {
		t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if len(meter.requests) != 1 || len(meter.attempts) != 1 || len(meter.finals) != 1 {
		t.Fatalf("meter calls=%d/%d/%d", len(meter.requests), len(meter.attempts), len(meter.finals))
	}
	request := meter.requests[0]
	final := meter.finals[0]
	if request.APIKeyID != "key-1" || request.APIKeyRevision != 4 || request.Protocol != metering.ProtocolOpenAI ||
		request.Endpoint != metering.EndpointChatCompletions || request.LogicalModelID != "logical-1" || request.Priority != 2 {
		t.Fatalf("request input=%+v", request)
	}
	if meter.attempts[0].BackendID != "backend-1" || meter.attempts[0].PhysicalModelID != "physical-1" ||
		final.Status != metering.StatusSucceeded || final.HTTPStatus != 200 || final.AttemptID != "ba-metered" ||
		final.Usage == nil || final.Usage.InputTokens != 7 || final.Usage.OutputTokens != 3 ||
		final.Usage.Source != metering.UsageUpstream || final.Usage.Accuracy != metering.UsageExact ||
		final.TimingAccuracy != metering.TimingApproximate || final.FirstTokenAt == nil || final.UpstreamStatus == nil || *final.UpstreamStatus != 200 {
		t.Fatalf("attempt/final=%+v/%+v", meter.attempts[0], final)
	}
}

func TestServicePersistsClaudeStreamingUsageAndFailureCodes(t *testing.T) {
	t.Run("stream success", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			response.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(response, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n")
			_, _ = io.WriteString(response, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(response, "data: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}\n\n")
			_, _ = io.WriteString(response, "data: [DONE]\n\n")
		}))
		defer upstream.Close()
		meter := &fakeMeter{}
		service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter})
		if err != nil {
			t.Fatal(err)
		}
		response := serveClaudeMessage(service, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}},
			`{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"private"}],"stream":true}`)
		if response.Code != http.StatusOK {
			t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
		}
		meter.mu.Lock()
		defer meter.mu.Unlock()
		if len(meter.finals) != 1 || meter.requests[0].Protocol != metering.ProtocolClaude ||
			meter.finals[0].Usage == nil || meter.finals[0].Usage.InputTokens != 5 ||
			meter.finals[0].Usage.OutputTokens != 1 || meter.finals[0].TimingAccuracy != metering.TimingExact {
			t.Fatalf("meter request/final=%+v/%+v", meter.requests, meter.finals)
		}
	})

	t.Run("upstream failure", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(response, "secret")
		}))
		defer upstream.Close()
		meter := &fakeMeter{}
		service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter})
		if err != nil {
			t.Fatal(err)
		}
		response := serveChat(service, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}},
			`{"model":"logical/chat","messages":[{"role":"user","content":"private"}]}`)
		if response.Code != http.StatusBadGateway {
			t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
		}
		meter.mu.Lock()
		defer meter.mu.Unlock()
		if len(meter.finals) != 1 || meter.finals[0].Status != metering.StatusFailed ||
			meter.finals[0].ErrorCode != "upstream_error" || meter.finals[0].Usage != nil ||
			meter.finals[0].UpstreamStatus == nil || *meter.finals[0].UpstreamStatus != 500 {
			t.Fatalf("failure final=%+v", meter.finals)
		}
	})
}

func TestServiceFailsClosedBeforeUpstreamWhenMeterCannotBegin(t *testing.T) {
	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { upstreamCalls++ }))
	defer upstream.Close()
	meterErr := errors.New("meter unavailable")
	meter := &fakeMeter{beginErr: meterErr}
	var reported []error
	service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{
		Meter: meter, OnMeteringError: func(err error) { reported = append(reported, err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}},
		`{"model":"logical/chat","messages":[{"role":"user","content":"private"}]}`)
	if response.Code != http.StatusInternalServerError || upstreamCalls != 0 || len(reported) != 1 || !errors.Is(reported[0], meterErr) {
		t.Fatalf("response/upstream/reported=%d/%d/%v", response.Code, upstreamCalls, reported)
	}
	if len(meter.attempts) != 0 || len(meter.finals) != 0 {
		t.Fatalf("unexpected metering after failed begin=%+v/%+v", meter.attempts, meter.finals)
	}
}

func TestServiceDoesNotMeterUnauthorizedOrMissingLogicalModel(t *testing.T) {
	meter := &fakeMeter{}
	fake := &fakeInferenceCatalog{dispatchErr: catalog.ErrLogicalModelNotFound}
	service, err := NewService(fake, scheduler.NewBroker(), Options{Meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	response := serveChat(service, apikey.Principal{APIKeyID: "key-1", Revision: 1},
		`{"model":"not-granted","messages":[{"role":"user","content":"private"}]}`)
	if response.Code != http.StatusNotFound || len(meter.requests) != 0 {
		t.Fatalf("response=%d meter requests=%+v", response.Code, meter.requests)
	}
}

func TestServiceRecordsPromptCacheReadTokens(t *testing.T) {
	cases := []struct {
		name       string
		claude     bool
		stream     bool
		wire       func(body string) string
		request    string
		wantCached int64
	}{
		{
			name: "chat json details", wire: func(body string) string {
				return `{"id":"x","model":"physical","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":40}}}`
			}, request: `{"model":"logical/chat","messages":[{"role":"user","content":"x"}]}`,
			wantCached: 40,
		},
		{
			name: "chat json deepseek field clamped", wire: func(body string) string {
				return `{"id":"x","model":"physical","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_cache_hit_tokens":150}}`
			}, request: `{"model":"logical/chat","messages":[{"role":"user","content":"x"}]}`,
			wantCached: 100,
		},
		{
			name: "chat json without cache detail", wire: func(body string) string {
				return `{"id":"x","model":"physical","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":100,"completion_tokens":5}}`
			}, request: `{"model":"logical/chat","messages":[{"role":"user","content":"x"}]}`,
			wantCached: 0,
		},
		{
			name: "chat sse cache hit", stream: true, wire: func(body string) string {
				return "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
					"data: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5,\"prompt_cache_hit_tokens\":70}}\n\ndata: [DONE]\n\n"
			}, request: `{"model":"logical/chat","messages":[{"role":"user","content":"x"}],"stream":true}`,
			wantCached: 70,
		},
		{
			name: "claude json details", claude: true, wire: func(body string) string {
				return `{"id":"x","model":"physical","choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":7}}}`
			}, request: `{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"x"}]}`,
			wantCached: 20,
		},
		{
			name: "claude stream cache hit", claude: true, stream: true, wire: func(body string) string {
				return "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"role\":\"assistant\"}}],\"usage\":{\"prompt_tokens\":50,\"prompt_cache_hit_tokens\":20}}\n\n" +
					"data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
					"data: {\"id\":\"x\",\"choices\":[],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":4,\"prompt_cache_hit_tokens\":20}}\n\ndata: [DONE]\n\n"
			}, request: `{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"x"}],"stream":true}`,
			wantCached: 20,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				response.Header().Set("Content-Type", "application/json")
				if tc.stream {
					response.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = io.WriteString(response, tc.wire(""))
			}))
			defer upstream.Close()
			meter := &fakeMeter{}
			service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter})
			if err != nil {
				t.Fatal(err)
			}
			principal := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}
			var response *httptest.ResponseRecorder
			if tc.claude {
				response = serveClaudeMessage(service, principal, tc.request)
			} else {
				response = serveChat(service, principal, tc.request)
			}
			if response.Code != http.StatusOK {
				t.Fatalf("response=%d body=%s", response.Code, response.Body.String())
			}
			meter.mu.Lock()
			defer meter.mu.Unlock()
			if len(meter.finals) != 1 || meter.finals[0].Usage == nil {
				t.Fatalf("finals=%+v", meter.finals)
			}
			usage := meter.finals[0].Usage
			if usage.CachedInputTokens != tc.wantCached {
				t.Fatalf("cached=%d want %d (usage=%+v)", usage.CachedInputTokens, tc.wantCached, usage)
			}
			if usage.CachedInputTokens > usage.InputTokens {
				t.Fatalf("cached %d exceeds input %d", usage.CachedInputTokens, usage.InputTokens)
			}
		})
	}
}

func TestToolCapabilityOnContinuation(t *testing.T) {
	for _, msg := range []chatMessage{{Role: "tool", ToolCallID: "c"}, {Role: "assistant", ToolCalls: []chatToolCall{{}}}} {
		if !(chatRequest{Messages: []chatMessage{msg}}).usesTools() {
			t.Fatal("tool history lost capability")
		}
	}
	if (chatRequest{Messages: []chatMessage{{Role: "user"}}}).usesTools() {
		t.Fatal("text-only request gained tool capability")
	}
}
