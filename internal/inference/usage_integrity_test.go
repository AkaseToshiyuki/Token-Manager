package inference

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type disconnectedWriter struct{ *httptest.ResponseRecorder }

func (writer disconnectedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

const integrityJSON = `{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`

func TestCompletedUpstreamUsageSurvivesClientWriteFailure(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, integrityJSON)
	}))
	defer upstream.Close()
	for _, protocol := range []string{"openai", "claude"} {
		t.Run(protocol, func(t *testing.T) {
			meter := &fakeMeter{}
			service, err := NewService(inferenceCatalogForURL(upstream.URL), scheduler.NewBroker(), Options{Meter: meter})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"logical/chat","max_tokens":16,"messages":[{"role":"user","content":"test"}]}`))
			request.Header.Set("Content-Type", "application/json")
			writer := disconnectedWriter{httptest.NewRecorder()}
			principal := apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}}
			if protocol == "openai" {
				service.ServeChat(writer, request, principal)
			} else {
				service.ServeMessage(writer, request, principal)
			}
			if len(meter.finals) != 1 {
				t.Fatalf("finalizations: %d", len(meter.finals))
			}
			if targets := service.broker.Snapshot(); len(targets) != 1 || targets[0].ErrorPenalty != 0 || targets[0].Inflight != 0 {
				t.Fatalf("downstream failure changed target health or capacity: %+v", targets)
			}
			final := meter.finals[0]
			if final.Status != metering.StatusFailed || final.Usage == nil || final.Usage.InputTokens != 5 || final.Usage.OutputTokens != 2 {
				t.Fatalf("lost usage or incorrect success: %+v", final)
			}
		})
	}
}

func TestRejectUsageOverflowBeforeWritingJSON(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		t.Run(protocol, func(t *testing.T) {
			body := strings.Replace(integrityJSON, `"prompt_tokens":5`, `"prompt_tokens":9223372036854775807`, 1)
			w := httptest.NewRecorder()
			var observation responseObservation
			var err error
			if protocol == "openai" {
				observation, err = forwardChatJSON(w, strings.NewReader(body), "chat", time.Now)
			} else {
				observation, err = claudeResponder{}.forwardClaudeJSON(w, strings.NewReader(body), "chat", time.Now)
			}
			if !errors.Is(err, errInvalidUpstreamResponse) || observation.Started || observation.UsageObserved || w.Body.Len() != 0 {
				t.Fatalf("overflow accepted: %+v %v", observation, err)
			}
		})
	}
}

func TestUsagePersistenceRange(t *testing.T) {
	for _, protocol := range []string{"openai", "claude"} {
		for _, count := range []int64{metering.MaximumMeteredTokens, metering.MaximumMeteredTokens + 1} {
			for _, field := range []string{"prompt_tokens", "completion_tokens"} {
				t.Run(fmt.Sprintf("%s/%s/%d", protocol, field, count), func(t *testing.T) {
					body := `{"id":"x","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0}}`
					body = strings.Replace(body, fmt.Sprintf(`"%s":0`, field), fmt.Sprintf(`"%s":%d`, field, count), 1)
					w := httptest.NewRecorder()
					var observation responseObservation
					var err error
					if protocol == "openai" {
						observation, err = forwardChatJSON(w, strings.NewReader(body), "chat", time.Now)
					} else {
						observation, err = claudeResponder{}.forwardClaudeJSON(w, strings.NewReader(body), "chat", time.Now)
					}
					if count == metering.MaximumMeteredTokens {
						if err != nil || !observation.Completed || !observation.UsageObserved || observation.InputTokens+observation.OutputTokens != count {
							t.Fatalf("valid boundary rejected: %+v %v", observation, err)
						}
					} else if !errors.Is(err, errInvalidUpstreamResponse) || observation.Started || w.Body.Len() != 0 {
						t.Fatalf("out-of-range usage accepted: %+v %v", observation, err)
					}
				})
			}
		}
	}
}

func TestStreamUsageSurvivesInterruptedResponse(t *testing.T) {
	const first = "data: " + `{"id":"x","choices":[{"delta":{"content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}` + "\n\n"
	const invalid = "data: " + `{"id":"x","choices":[],"usage":{"prompt_tokens":1000000001,"completion_tokens":2}}` + "\n\n"
	for _, protocol := range []string{"openai", "claude"} {
		for _, failure := range []string{"client-write", "invalid-later-usage", "missing-done"} {
			t.Run(protocol+"/"+failure, func(t *testing.T) {
				var writer http.ResponseWriter = httptest.NewRecorder()
				body := first
				expected := errInvalidUpstreamResponse
				if failure == "client-write" {
					writer = disconnectedWriter{httptest.NewRecorder()}
					expected = io.ErrClosedPipe
				} else if failure == "invalid-later-usage" {
					body += invalid
				}
				var observation responseObservation
				var err error
				if protocol == "openai" {
					observation, err = forwardChatSSE(writer, strings.NewReader(body), true, "chat", time.Now)
				} else {
					observation, err = claudeResponder{}.forwardClaudeSSE(writer, strings.NewReader(body), "chat", time.Now)
				}
				if !errors.Is(err, expected) || observation.Completed || !observation.UsageObserved || observation.InputTokens != 5 || observation.OutputTokens != 2 {
					t.Fatalf("lost trusted usage on %s: %+v %v", failure, observation, err)
				}
			})
		}
	}
}

func TestClaudePartialUsageDoesNotReplaceOrCreateExactPair(t *testing.T) {
	for _, tc := range []struct {
		first string
		exact bool
	}{
		{`{"prompt_tokens":5,"completion_tokens":2}`, true},
		{`{"prompt_tokens":5}`, false},
	} {
		stream := wire(`{"id":"x","choices":[{"delta":{"content":"x"}}],"usage":`+tc.first+`}`, `{"id":"x","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":7}}`, "[DONE]")
		obs, err := claudeResponder{}.forwardClaudeSSE(httptest.NewRecorder(), strings.NewReader(stream), "chat", time.Now)
		if err != nil || obs.UsageObserved != tc.exact || tc.exact && (obs.InputTokens != 5 || obs.OutputTokens != 2) {
			t.Fatalf("observation=%+v err=%v", obs, err)
		}
	}
}

func TestClaudeRejectsUsageOnUnidentifiedFirstFrame(t *testing.T) {
	body := wire(`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, "[DONE]")
	obs, err := claudeResponder{}.forwardClaudeSSE(httptest.NewRecorder(), strings.NewReader(body), "chat", time.Now)
	if !errors.Is(err, errInvalidUpstreamResponse) || obs.Started || obs.UsageObserved {
		t.Fatalf("unexpected initial observation %+v, err %v", obs, err)
	}
}
