package inference

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// Discard client output: measure the relay itself, not accumulation by a test recorder.
type benchmarkStreamSink struct{ header http.Header }

func (s benchmarkStreamSink) Header() http.Header         { return s.header }
func (s benchmarkStreamSink) WriteHeader(int)             {}
func (s benchmarkStreamSink) Write(p []byte) (int, error) { return len(p), nil }
func (s benchmarkStreamSink) Flush()                      {}

func BenchmarkHarnessRelay(b *testing.B) {
	const delta = "data: " + `{"id":"chunk","model":"physical","choices":[{"index":0,"delta":{"content":"x"},"finish_reason":null}]}` + "\n\n"
	const end = "data: " + `{"id":"chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: " + `{"id":"chunk","choices":[],"usage":{"prompt_tokens":17,"completion_tokens":64}}` + "\n\n" + "data: [DONE]\n\n"
	wire := strings.Repeat(delta, 64) + end
	for _, protocol := range []string{"openai", "claude"} {
		b.Run(protocol+"-64", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			for b.Loop() {
				sink := benchmarkStreamSink{make(http.Header)}
				var obs responseObservation
				var err error
				if protocol == "openai" {
					obs, err = forwardChatSSE(sink, strings.NewReader(wire), true, "logical", time.Now)
				} else {
					obs, err = claudeResponder{}.forwardClaudeSSE(sink, strings.NewReader(wire), "logical", time.Now)
				}
				if err != nil || !obs.Completed || !obs.UsageObserved || obs.InputTokens != 17 || obs.OutputTokens != 64 {
					b.Fatalf("relay observation=%+v err=%v", obs, err)
				}
			}
		})
	}
}
