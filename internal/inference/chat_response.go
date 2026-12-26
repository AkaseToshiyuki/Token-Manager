package inference

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const (
	maximumJSONResponseBytes = 16 << 20
	maximumSSEEventBytes     = 1 << 20
	maximumSSEResponseBytes  = 64 << 20
)

var (
	errInvalidUpstreamResponse = errors.New("invalid upstream response")
	errUpstreamOverloaded      = errors.New("upstream overloaded")
	errUpstreamRejected        = errors.New("upstream rejected request")
	errUpstreamFailed          = errors.New("upstream failed")
	errClientWrite             = errors.New("client response write failed")
)

// upstreamErrorPresent 判定响应帧的 error 字段是否携带真实错误。部分网关
// 包装器（OneAPI/new-api 等）在成功响应里携带 "error": null 或空对象，
// 那不是错误帧。
func upstreamErrorPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("{}"))
}

// Classify downstream failures at the writer, independently of when the
// server receives the client cancellation signal.
type clientResponseWriter struct{ http.ResponseWriter }

func (w clientResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w clientResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	if err != nil {
		err = errors.Join(errClientWrite, err)
	}
	return n, err
}

func (w clientResponseWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return errors.Join(errClientWrite, err)
	}
	return err
}

type responseObservation struct {
	Started      bool
	Completed    bool
	LastTokenAt  time.Time
	FirstTokenAt time.Time
	InputTokens  int64
	OutputTokens int64
	// CachedInputTokens 是最新观测到的缓存命中输入读数（已钳制到输入内）。
	CachedInputTokens int64
	UsageObserved     bool
	usageSummary      bool // standalone usage frame, independent of stream completion
}

func (o *responseObservation) delivered(at time.Time) {
	if o.FirstTokenAt.IsZero() {
		o.FirstTokenAt = at
	}
	o.LastTokenAt = at
}

func forwardChatResponse(
	response http.ResponseWriter,
	upstream upstreamhttp.StreamingResponse,
	stream bool,
	exposeUsage bool,
	logicalModel string,
	now func() time.Time,
	track ...*InflightRecord,
) (responseObservation, error) {
	if upstream.StatusCode == http.StatusTooManyRequests {
		return responseObservation{}, errUpstreamOverloaded
	}
	if upstream.StatusCode >= 400 && upstream.StatusCode < 500 {
		return responseObservation{}, classifyInputRejection(upstream)
	}
	if upstream.StatusCode != http.StatusOK {
		return responseObservation{}, errUpstreamFailed
	}
	mediaType, _, err := mime.ParseMediaType(upstream.Header.Get("Content-Type"))
	if err != nil {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	if stream {
		if mediaType != "text/event-stream" {
			return responseObservation{}, errInvalidUpstreamResponse
		}
		return forwardChatSSE(response, upstream.Body, exposeUsage, logicalModel, now, track...)
	}
	if mediaType != "application/json" {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	return forwardChatJSON(response, upstream.Body, logicalModel, now, track...)
}

func forwardChatJSON(
	response http.ResponseWriter,
	body io.Reader,
	logicalModel string,
	now func() time.Time,
	track ...*InflightRecord,
) (responseObservation, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maximumJSONResponseBytes+1))
	if len(raw) == 0 {
		return responseObservation{}, errEmptyUpstream
	}
	if err != nil || len(raw) > maximumJSONResponseBytes {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	defer clear(raw)
	encodedModel, _ := json.Marshal(logicalModel)
	document, inputTokens, outputTokens, cachedRead, usageObserved, _, err := rewriteResponseDocument(raw, encodedModel, true, true, nil)
	if err != nil {
		return responseObservation{}, err
	}
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusOK)
	observation := responseObservation{
		Started:     true,
		InputTokens: inputTokens, OutputTokens: outputTokens, CachedInputTokens: cachedRead, UsageObserved: usageObserved,
	}
	if _, err := response.Write(document); err != nil {
		clear(document)
		return observation, err
	}
	clear(document)
	observation.delivered(now())
	// 非流式响应一次性到达：在途观测只有最终读数，没有中间速度。
	observeProgress(track, observation, now())
	observation.Completed = true
	return observation, nil
}

func forwardChatSSE(
	response http.ResponseWriter,
	body io.Reader,
	exposeUsage bool,
	logicalModel string,
	now func() time.Time,
	track ...*InflightRecord,
) (responseObservation, error) {
	observation := responseObservation{}
	done := false
	var usageState chatStreamUsage
	encodedModel, _ := json.Marshal(logicalModel)
	err := readDataEvents(body, func(data []byte) error {
		if bytes.Equal(data, []byte("[DONE]")) {
			if done {
				return errInvalidUpstreamResponse
			}
			done = true
			// Some servers put the final totals on a content frame only.
			if usageState.pending != nil {
				summary, err := json.Marshal(usageState.pending)
				if err != nil {
					return errInvalidUpstreamResponse
				}
				if err = writeSSEData(response, summary, &observation); err != nil {
					return err
				}
			}
			return writeSSEData(response, []byte("[DONE]"), &observation)
		}
		if done {
			return errInvalidUpstreamResponse
		}
		var hasContent bool
		rewritten, inputTokens, outputTokens, cachedRead, usageObserved, skip, err := rewriteChatDocument(
			data, encodedModel, false, exposeUsage, &hasContent, &usageState,
		)
		if err != nil {
			return err
		}
		defer clear(rewritten)
		if !observation.UsageObserved && outputTokens > observation.OutputTokens {
			observation.OutputTokens = outputTokens
		}
		if usageObserved {
			observation.InputTokens = inputTokens
			observation.OutputTokens = outputTokens
			observation.CachedInputTokens = cachedRead
			observation.usageSummary = usageState.summary
			observation.UsageObserved = true
		}
		if usageObserved && !hasContent && len(track) > 0 {
			track[0].observeUsage(outputTokens, inputTokens, now())
		}
		if skip {
			return nil
		}
		err = writeSSEData(response, rewritten, &observation)
		if err == nil && hasContent {
			observation.delivered(now())
			observeProgress(track, observation, observation.LastTokenAt)
		}
		return err
	})
	if err != nil {
		return observation, err
	}
	if !done {
		return observation, errInvalidUpstreamResponse
	}
	observation.Completed = true
	return observation, nil
}

func writeSSEData(
	response http.ResponseWriter,
	data []byte,
	observation *responseObservation,
) error {
	if !observation.Started {
		response.Header().Set("Content-Type", "text/event-stream")
		response.Header().Set("Cache-Control", "no-store")
		response.Header().Set("X-Accel-Buffering", "no")
		response.WriteHeader(http.StatusOK)
		observation.Started = true
	}
	payload := append(append([]byte("data: "), data...), '\n', '\n')
	defer clear(payload)
	if _, err := response.Write(payload); err != nil {
		return err
	}
	if err := http.NewResponseController(response).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	return nil
}

type chatStreamUsage struct {
	summary bool
	pending map[string]json.RawMessage
	prompt  streamPromptUsage
}

func rewriteResponseDocument(raw []byte, encodedModel json.RawMessage, requireChoices, exposeUsage bool, hasContent *bool) ([]byte, int64, int64, int64, bool, bool, error) {
	return rewriteChatDocument(raw, encodedModel, requireChoices, exposeUsage, hasContent, nil)
}

func rewriteChatDocument(
	raw []byte,
	encodedModel json.RawMessage,
	requireChoices bool,
	exposeUsage bool,
	hasContent *bool,
	state *chatStreamUsage,
) ([]byte, int64, int64, int64, bool, bool, error) {
	var offsets deltaOffsets
	var inspect *deltaOffsets
	if hasContent != nil {
		inspect = &offsets
	}
	if err := inspectWireJSON(raw, inspect); err != nil {
		return nil, 0, 0, 0, false, false, errInvalidUpstreamResponse
	}
	// Preserve the wire representation when only the model string changes.
	// Multiline data must be compacted before writing a single SSE data line.
	if inspect != nil && !offsets.fallback && offsets.modelEnd > 0 && offsets.choicesEnd > 0 &&
		bytes.IndexAny(raw, "\r\n<>&") < 0 && utf8.Valid(raw) {
		*hasContent = contentInChoices(raw[offsets.choicesStart:offsets.choicesEnd])
		rewritten := make([]byte, 0, len(raw)-(offsets.modelEnd-offsets.modelStart)+len(encodedModel))
		rewritten = append(rewritten, raw[:offsets.modelStart]...)
		rewritten = append(rewritten, encodedModel...)
		rewritten = append(rewritten, raw[offsets.modelEnd:]...)
		return rewritten, 0, 0, 0, false, false, nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil || len(document) == 0 {
		return nil, 0, 0, 0, false, false, errInvalidUpstreamResponse
	}
	if raw := document["error"]; upstreamErrorPresent(raw) {
		return nil, 0, 0, 0, false, false, errUpstreamFailed
	}
	choices, choicesExist := document["choices"]
	if requireChoices && !choicesExist {
		return nil, 0, 0, 0, false, false, errInvalidUpstreamResponse
	}
	choicesEmpty := false
	if choicesExist {
		// RawMessage is a complete, syntax-checked value with no outer
		// whitespace. We only need the array's emptiness, not copies of its
		// elements. Preserve the slice decoder's acceptance of JSON null.
		switch choices[0] {
		case '[':
			choicesEmpty = len(bytes.TrimSpace(choices[1:len(choices)-1])) == 0
		case 'n':
			choicesEmpty = true
		default:
			return nil, 0, 0, 0, false, false, errInvalidUpstreamResponse
		}
	}
	if hasContent != nil && !choicesEmpty {
		*hasContent = contentInChoices(choices)
	}
	document["model"] = encodedModel
	usage, usageExists := document["usage"]
	meta, err := decodeUsage(usage)
	if err != nil {
		return nil, 0, 0, 0, false, false, err
	}
	inputTokens, outputTokens, err := meta.totals(false)
	observed := meta.complete()
	if err != nil {
		return nil, 0, 0, 0, false, false, err
	}
	var cached int64
	if state != nil {
		state.prompt.observe(meta)
		if observed {
			state.summary = choicesEmpty
		}
		cached = state.prompt.cachedRead()
		if observed && state.prompt.read != nil && len(meta.DeepSeekRead) == 0 && len(meta.TopLevelRead) == 0 {
			meta.TopLevelRead, _ = json.Marshal(*state.prompt.read)
		}
	} else {
		cached = meta.cachedReadTokens(inputTokens)
	}
	hideUsage := !exposeUsage || (!requireChoices && usageExists && !observed && !bytes.Equal(usage, []byte("null")))
	if hideUsage {
		delete(document, "usage")
	} else if observed {
		// vLLM continuous_usage_stats is cumulative. Only expose one
		// summary to clients that may add usage across all chunks.
		if state != nil && !choicesEmpty {
			if state.pending == nil {
				state.pending = map[string]json.RawMessage{"model": encodedModel, "choices": json.RawMessage("[]")}
			}
			for _, key := range []string{"id", "object", "created"} {
				if value, ok := document[key]; ok {
					state.pending[key] = value
				}
			}
			state.pending["usage"] = meta.canonicalChatUsage(usage, inputTokens)
			delete(document, "usage")
		} else {
			if state != nil {
				state.pending = nil
			}
			document["usage"] = meta.canonicalChatUsage(usage, inputTokens)
		}
	}
	rewritten, err := json.Marshal(document)
	if err != nil {
		return nil, 0, 0, 0, false, false, fmt.Errorf("%w: encode response", errInvalidUpstreamResponse)
	}
	skip := hideUsage && usageExists && choicesExist && choicesEmpty
	return rewritten, inputTokens, outputTokens, cached, observed, skip, nil
}

// A role, finish reason or empty argument fragment can precede the first model output.
func contentInChoices(raw json.RawMessage) bool {
	var choices []struct {
		Delta struct {
			Content          string
			Refusal          string
			FunctionCall     struct{ Name, Arguments string } `json:"function_call"`
			Reasoning        string
			ReasoningContent string          `json:"reasoning_content"`
			ReasoningText    string          `json:"reasoning_text"`
			ReasoningDetails json.RawMessage `json:"reasoning_details"`
			ToolCalls        []struct {
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
	}
	if json.Unmarshal(raw, &choices) != nil {
		return false
	}
	for _, c := range choices {
		d := c.Delta
		if d.Content != "" || d.Refusal != "" || d.FunctionCall.Name != "" || d.FunctionCall.Arguments != "" || d.Reasoning != "" || d.ReasoningContent != "" || d.ReasoningText != "" {
			return true
		}
		for _, call := range d.ToolCalls {
			if call.Function.Name != "" || call.Function.Arguments != "" {
				return true
			}
		}
		if len(d.ReasoningDetails) > 0 {
			var details []json.RawMessage
			if json.Unmarshal(d.ReasoningDetails, &details) == nil {
				for _, detail := range details {
					var part struct{ Text string }
					if json.Unmarshal(detail, &part) == nil && part.Text != "" {
						return true
					}
				}
			}
		}
	}
	return false
}
