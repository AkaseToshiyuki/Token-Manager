package inference

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const usageDeltas = `data: {"id":"x","choices":[{"index":0,"delta":{"role":"assistant"}}],"usage":{"prompt_tokens":229,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":128}}}

data: {"id":"x","choices":[{"index":0,"delta":{"reasoning":"a"}}],"usage":{"prompt_tokens":229,"completion_tokens":1}}

data: {"id":"x","choices":[{"index":0,"delta":{"content":"b"},"finish_reason":"stop"}],"usage":{"prompt_tokens":229,"completion_tokens":5}}

`
const usageSummary = `data: {"id":"x","choices":[],"usage":{"prompt_tokens":229,"completion_tokens":5,"total_tokens":234}}

`
const usageDone = "data: [DONE]\n\n"

func TestContinuousUsageOneSettlement(t *testing.T) {
	for _, summary := range []string{"", usageSummary} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"continuous_usage_stats":true`) {
				t.Error("missing vLLM option")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, usageDeltas+summary+usageDone)
		}))
		defer up.Close()
		cat := inferenceCatalogForURL(up.URL)
		cat.dispatch.Targets[0].Provider = catalog.ProviderVLLM
		meter := &fakeMeter{}
		service, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
		if err != nil {
			t.Fatal(err)
		}
		response := serveChat(service, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}, `{"model":"logical/chat","messages":[{"role":"user","content":"x"}],"stream":true,"stream_options":{"include_usage":true}}`)
		raw := response.Body.String()
		if response.Code != 200 || strings.Count(raw, `"usage":`) != 1 || !strings.Contains(raw, `"cached_tokens":128`) || !strings.Contains(raw, `"completion_tokens":5`) || !strings.HasSuffix(raw, usageDone) {
			t.Errorf("invalid summary %s", raw)
		}
		if len(meter.finals) != 1 || meter.finals[0].Usage == nil {
			t.Fatal("missing unique settlement")
		}
		u := meter.finals[0].Usage
		if u.InputTokens != 229 || u.OutputTokens != 5 || u.CachedInputTokens != 128 {
			t.Fatalf("usage %+v", u)
		}
	}
}

func TestStreamingProgressByProtocol(t *testing.T) {
	for _, kind := range []string{"chat", "messages", "responses"} {
		t.Run(kind, func(t *testing.T) {
			start := time.Unix(1800000000, 0)
			at := start
			now := func() time.Time { at = at.Add(10 * time.Millisecond); return at }
			tracker := NewInflightTracker()
			rec := tracker.Start("key", "route", 1, 999, start)
			rec.ObserveTarget("backend")
			w := httptest.NewRecorder()
			// Two delivered output events are needed for a speed sample.
			b := strings.NewReader(strings.Replace(usageDeltas, `"reasoning"`, `"content"`, 1) + usageSummary + usageDone)
			var obs responseObservation
			var err error
			switch kind {
			case "chat":
				obs, err = forwardChatSSE(w, b, false, "model", now, rec)
				if strings.Contains(w.Body.String(), `"usage"`) {
					t.Fatal("usage exposed")
				}
			case "messages":
				obs, err = claudeResponder{}.forwardClaudeSSE(w, b, "model", now, rec)
			case "responses":
				obs, err = forwardResponses(w, upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: b}, "model", true, chatRequest{}, now, rec)
			}
			if err != nil || !obs.Completed || obs.CachedInputTokens != 128 || obs.OutputTokens != 5 || obs.InputTokens != 229 {
				t.Fatalf("obs %+v err %v", obs, err)
			}
			snap := tracker.SnapshotAt(at)[0]
			if !snap.InputObserved || snap.InputTokens != 229 || snap.OutputTokens != 5 || snap.OutputTPS <= 0 || !snap.FirstTokenAt.After(start.Add(10*time.Millisecond)) {
				t.Fatalf("snapshot %+v", snap)
			}
			tracker.Finish(rec.ID())
			if got := tracker.OutputRates(at)[OutputResource{"route", "backend"}]; got != 0.5 {
				t.Fatalf("output/s = %f", got)
			}
		})
	}
}

func TestInterruptedVLLMStreamDoesNotSettleIntermediateUsage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, usageDeltas)
	}))
	defer up.Close()
	cat := inferenceCatalogForURL(up.URL)
	cat.dispatch.Targets[0].Provider = catalog.ProviderVLLM
	meter := &fakeMeter{}
	svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	serveChat(svc, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}, `{"model":"logical/chat","messages":[{"role":"user","content":"x"}],"stream":true}`)
	if len(meter.finals) != 1 || meter.finals[0].Usage != nil {
		t.Fatal("interrupted interim usage billed as final")
	}
}

func TestResponsesInterruptedVLLMUsage(t *testing.T) {
	for _, summary := range []string{"", usageSummary} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, usageDeltas+summary)
		}))
		defer up.Close()
		cat := inferenceCatalogForURL(up.URL)
		cat.dispatch.Targets[0].Provider = catalog.ProviderVLLM
		for _, stream := range []string{"false", "true"} {
			meter := &fakeMeter{}
			svc, err := NewService(cat, scheduler.NewBroker(), Options{Meter: meter})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"logical/chat","input":"x","stream":`+stream+`}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.ServeResponses(w, req, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
			if len(meter.finals) != 1 || meter.finals[0].Status != "failed" || (stream == "false" && w.Code != 502) {
				t.Fatalf("stream=%s unexpected outcome, HTTP %d", stream, w.Code)
			}
			u := meter.finals[0].Usage
			if (u != nil) != (summary != "") || (u != nil && (u.InputTokens != 229 || u.OutputTokens != 5)) {
				t.Fatalf("stream=%s summary=%t got usage=%+v", stream, summary != "", u)
			}
		}
	}
}

func TestInterruptedHiddenReasoningIsNotDelivered(t *testing.T) {
	const hidden = `{"id":"x","choices":[{"delta":{"reasoning_content":"private"}}],"usage":{"prompt_tokens":229,"completion_tokens":1}}`
	const visible = `{"id":"x","choices":[{"delta":{"content":"visible"}}]}`
	for _, protocol := range []string{"messages", "responses"} {
		for _, delivered := range []bool{false, true} {
			body := wire(hidden)
			if delivered {
				body += wire(visible)
			}
			// A standalone receipt followed by EOF without the completion marker.
			body += usageSummary
			w := httptest.NewRecorder()
			rec := NewInflightTracker().Start("key", "route", 0, 0, time.Now())
			var obs responseObservation
			var err error
			if protocol == "messages" {
				obs, err = claudeResponder{}.forwardClaudeSSE(w, strings.NewReader(body), "model", time.Now, rec)
			} else {
				obs, err = forwardResponses(w, upstreamhttp.StreamingResponse{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: strings.NewReader(body)}, "model", true, chatRequest{}, time.Now, rec)
			}
			snap := rec.tracker.Snapshot()[0]
			if err == nil || obs.Completed || !obs.UsageObserved || obs.OutputTokens != 5 || snap.OutputTokens != 5 || !obs.usageSummary {
				t.Fatalf("%s: interrupted generation lost receipt or progress: %+v", protocol, obs)
			}
			if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "visible") != delivered || !obs.FirstTokenAt.IsZero() != delivered || !obs.LastTokenAt.IsZero() != delivered || !snap.FirstTokenAt.IsZero() != delivered {
				t.Fatalf("%s: delivered=%t timing=%+v", protocol, delivered, obs)
			}
		}
	}
}
