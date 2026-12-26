package inference

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const maximumResponseTextBytes = 1 << 20

type responseMap = map[string]any
type responseRelay struct {
	patchTool                     bool
	names                         map[string]responseToolName
	w                             http.ResponseWriter
	model, id, upstreamID, finish string
	stream                        bool
	now                           func() time.Time
	track                         *InflightRecord
	created                       int64
	seq                           int
	prompt                        streamPromptUsage
	obs                           responseObservation
	text                          strings.Builder
	message                       bool
	calls                         []*streamTool
	argBytes                      int
	allowed                       map[string]bool
	parallel                      bool
	required                      string
}

func forwardResponses(w http.ResponseWriter, u upstreamhttp.StreamingResponse, model string, stream bool, request chatRequest, now func() time.Time, track ...*InflightRecord) (responseObservation, error) {
	switch {
	case u.StatusCode == 429:
		return responseObservation{}, errUpstreamOverloaded
	case u.StatusCode >= 400 && u.StatusCode < 500:
		return responseObservation{}, classifyInputRejection(u)
	case u.StatusCode != 200:
		return responseObservation{}, errUpstreamFailed
	}
	media, _, err := mime.ParseMediaType(u.Header.Get("Content-Type"))
	if err != nil || media != "text/event-stream" {
		return responseObservation{}, errInvalidUpstreamResponse
	}
	choice := request.ToolChoice
	var progress *InflightRecord
	if len(track) > 0 {
		progress = track[0]
	}
	s := &responseRelay{patchTool: request.patchTool, names: request.responseNames, w: w, model: model, id: "resp_" + rand.Text(), stream: stream, now: now, track: progress, allowed: map[string]bool{}, required: wireString(choice), parallel: request.ParallelToolCalls == nil || *request.ParallelToolCalls}
	for _, t := range request.Tools {
		s.allowed[t.Function.Name] = true
	}
	if object(choice) {
		var pick namedToolChoice
		if !strictValue(choice, &pick) {
			return responseObservation{}, errInvalidUpstreamResponse
		}
		s.allowed = map[string]bool{pick.Function.Name: true}
		s.required = "required"
	}
	done := false
	err = readDataEvents(u.Body, func(raw []byte) error {
		if done {
			return errInvalidUpstreamResponse
		}
		if bytes.Equal(raw, []byte("[DONE]")) {
			done = true
			return nil
		}
		return s.consume(raw)
	})
	if err == nil && (!done || s.upstreamID == "" || s.finish == "") {
		err = errInvalidUpstreamResponse
	}
	if err == nil {
		err = s.close()
	}
	if err != nil {
		if s.obs.Started && s.stream && errors.Is(err, errInvalidUpstreamResponse) {
			failed := s.document("failed", []any{})
			failed["error"] = responseMap{"code": "server_error", "message": "The local model returned an invalid or unsupported response."}
			_ = s.event("response.failed", responseMap{"response": failed})
		}
		return s.obs, err
	}
	s.obs.Completed = true
	return s.obs, nil
}

// observeProgress 把当前观测喂给在途记录（无记录时为空操作）。
func (s *responseRelay) observeProgress() {
	if s.track == nil {
		return
	}
	s.track.Observe(s.obs.OutputTokens, s.obs.InputTokens, s.obs.UsageObserved, s.now())
}

func (s *responseRelay) document(status string, output []any) responseMap {
	var usage any
	if s.obs.UsageObserved {
		counts := responseMap{"input_tokens": s.obs.InputTokens, "output_tokens": s.obs.OutputTokens, "total_tokens": s.obs.InputTokens + s.obs.OutputTokens}
		if s.prompt.read != nil && s.prompt.input == s.obs.InputTokens {
			counts["input_tokens_details"] = responseMap{"cached_tokens": *s.prompt.read}
		}
		usage = counts
	}
	var incomplete any
	if status == "incomplete" {
		incomplete = responseMap{"reason": "max_output_tokens"}
	}
	return responseMap{"id": s.id, "object": "response", "created_at": s.created, "model": s.model, "status": status, "error": nil, "incomplete_details": incomplete, "output": output, "usage": usage, "store": false}
}
func (s *responseRelay) event(typ string, o responseMap) error {
	if !s.stream {
		return nil
	}
	o["type"] = typ
	o["sequence_number"] = s.seq
	s.seq++
	v, err := json.Marshal(o)
	if err != nil {
		return err
	}
	defer clear(v)
	if !s.obs.Started {
		s.w.Header().Set("Content-Type", "text/event-stream")
		s.w.Header().Set("X-Accel-Buffering", "no")
		s.w.Header().Set("Cache-Control", "no-store")
		s.w.WriteHeader(200)
		s.obs.Started = true
	}
	data := make([]byte, 0, len(v)+len(typ)+17)
	data = append(data, "event: "...)
	data = append(data, typ...)
	data = append(data, "\ndata: "...)
	data = append(data, v...)
	data = append(data, '\n', '\n')
	defer clear(data)
	if _, err = s.w.Write(data); err != nil {
		return err
	}
	err = http.NewResponseController(s.w).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}
func (s *responseRelay) messageID() string { return "msg_" + s.id[5:] }
func (s *responseRelay) part(text string) responseMap {
	return responseMap{"type": "output_text", "text": text, "annotations": []any{}}
}
func (s *responseRelay) messageItem(status string, content []any) responseMap {
	return responseMap{"type": "message", "id": s.messageID(), "role": "assistant", "status": status, "content": content}
}
func (s *responseRelay) toolItem(i int, status, args string) responseMap {
	t := s.calls[i]
	item := responseMap{"type": "function_call", "id": "fc_" + s.id[5:] + "_" + strconv.Itoa(i), "call_id": t.id, "name": t.name, "arguments": args, "status": status}
	if s.patchTool && t.name == "apply_patch" {
		item["type"] = "custom_tool_call"
		item["input"] = args
		delete(item, "arguments")
	}
	if original, ok := s.names[t.name]; ok {
		item["namespace"] = original.namespace
		item["name"] = original.name
	}
	return item
}
func (s *responseRelay) textDelta(text string) error {
	if len(s.calls) > 0 || len(text) > maximumResponseTextBytes-s.text.Len() {
		return errInvalidUpstreamResponse
	}
	if !s.message {
		s.message = true
		if e := s.event("response.output_item.added", responseMap{"output_index": 0, "item": s.messageItem("in_progress", []any{})}); e != nil {
			return e
		}
		if e := s.event("response.content_part.added", responseMap{"output_index": 0, "content_index": 0, "item_id": s.messageID(), "part": s.part("")}); e != nil {
			return e
		}
	}
	if text == "" {
		return nil
	}
	s.text.WriteString(text)
	err := s.event("response.output_text.delta", responseMap{"output_index": 0, "content_index": 0, "item_id": s.messageID(), "delta": text})
	if err == nil && s.stream {
		s.obs.delivered(s.now())
		s.observeProgress()
	}
	return err
}
func (s *responseRelay) toolDeltas(raw []byte) error {
	items, ok := wireArray(raw, maxToolCalls)
	if !ok {
		return errInvalidUpstreamResponse
	}
	for _, r := range items {
		var d toolDelta
		if !strictValue(r, &d) || d.Index == nil || *d.Index < 0 || *d.Index >= maxToolCalls || *d.Index > len(s.calls) || d.Type != "" && d.Type != "function" {
			return errInvalidUpstreamResponse
		}
		i := *d.Index
		oi := i
		if s.message {
			oi++
		}
		if i == len(s.calls) {
			if !toolID(d.ID) || !s.allowed[d.Function.Name] || s.required == "none" || (!s.parallel && i != 0) {
				return errInvalidUpstreamResponse
			}
			for _, v := range s.calls {
				if v.id == d.ID {
					return errInvalidUpstreamResponse
				}
			}
			s.calls = append(s.calls, &streamTool{id: d.ID, name: d.Function.Name})
			if e := s.event("response.output_item.added", responseMap{"output_index": oi, "item": s.toolItem(i, "in_progress", "")}); e != nil {
				return e
			}
			if s.stream {
				s.obs.delivered(s.now())
				s.observeProgress()
			}
		}
		t := s.calls[i]
		if d.ID != "" && t.id != d.ID || d.Function.Name != "" && t.name != d.Function.Name {
			return errInvalidUpstreamResponse
		}
		arg := d.Function.Arguments
		if len(arg) > maxToolArgumentBytes-s.argBytes {
			return errInvalidUpstreamResponse
		}
		s.argBytes += len(arg)
		t.arguments.WriteString(arg)
		if arg != "" && !(s.patchTool && t.name == "apply_patch") {
			if e := s.event("response.function_call_arguments.delta", responseMap{"output_index": oi, "item_id": s.toolItem(i, "", "")["id"], "delta": arg}); e != nil {
				return e
			}
			if s.stream {
				s.obs.delivered(s.now())
				s.observeProgress()
			}
		}
	}
	return nil
}
func (s *responseRelay) consume(raw []byte) error {
	if !utf8.Valid(raw) || uniqueWireJSON(raw) != nil {
		return errInvalidUpstreamResponse
	}
	var chunk struct {
		ID      string
		Error   json.RawMessage
		Choices json.RawMessage
		Usage   json.RawMessage
	}
	if json.Unmarshal(raw, &chunk) != nil || upstreamErrorPresent(chunk.Error) || (s.upstreamID == "" && chunk.ID == "") || len(chunk.ID) > 512 {
		return errInvalidUpstreamResponse
	}
	choices, ok := wireArray(chunk.Choices, 1)
	if !ok {
		return errInvalidUpstreamResponse
	}
	if s.upstreamID == "" {
		s.upstreamID = chunk.ID
		s.created = s.now().Unix()
		if e := s.event("response.created", responseMap{"response": s.document("in_progress", []any{})}); e != nil {
			return e
		}
	} else if chunk.ID != "" && s.upstreamID != chunk.ID {
		return errInvalidUpstreamResponse
	}
	meta, e := decodeUsage(chunk.Usage)
	if e != nil {
		return e
	}
	in, out, e := meta.totals(false)
	if e != nil {
		return e
	}
	s.prompt.observe(meta)
	s.obs.CachedInputTokens = s.prompt.cachedRead()
	if meta.complete() {
		s.obs.InputTokens = in
		s.obs.OutputTokens = out
		s.obs.UsageObserved = true
		s.obs.usageSummary = len(choices) == 0
		if s.track != nil {
			s.track.observeUsage(out, in, s.now())
		}
	}
	if len(choices) == 0 {
		return nil
	}
	var c struct {
		Index        int
		Delta        json.RawMessage
		FinishReason *string `json:"finish_reason"`
	}
	if json.Unmarshal(choices[0], &c) != nil || c.Index != 0 || s.finish != "" {
		return errInvalidUpstreamResponse
	}
	d, ok := wireObject(c.Delta, "role", "content", "tool_calls", "reasoning_content", "reasoning", "reasoning_text", "reasoning_details", "refusal", "function_call")
	if !ok {
		return errInvalidUpstreamResponse
	}
	// Local backends stream private reasoning before their answer or tool call.
	for _, k := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
		if a := d[k]; a != nil && a[0] != '"' && string(a) != "null" {
			return errInvalidUpstreamResponse
		}
	}
	for _, k := range []string{"reasoning_details", "refusal", "function_call"} {
		a := d[k]
		if a != nil && !bytes.Equal(a, []byte("null")) && !bytes.Equal(a, []byte("\"\"")) && !bytes.Equal(a, []byte("[]")) {
			return errInvalidUpstreamResponse
		}
	}
	if role := d["role"]; role != nil && !bytes.Equal(role, []byte("null")) && wireString(role) != "assistant" {
		return errInvalidUpstreamResponse
	}
	if content := d["content"]; content != nil && !bytes.Equal(content, []byte("null")) {
		if content[0] != '"' {
			return errInvalidUpstreamResponse
		}
		text := wireString(content)
		if text != "" {
			if e := s.textDelta(text); e != nil {
				return e
			}
		}
	}
	if t := d["tool_calls"]; unsupportedClaudeField(t) {
		if e := s.toolDeltas(t); e != nil {
			return e
		}
	}
	if c.FinishReason != nil {
		switch *c.FinishReason {
		case "stop", "tool_calls", "length":
			s.finish = *c.FinishReason
		default:
			return errInvalidUpstreamResponse
		}
	}
	return nil
}
func (s *responseRelay) close() error {
	if s.finish != "length" && ((s.finish == "tool_calls") != (len(s.calls) > 0) || s.required == "required" && len(s.calls) == 0) {
		return errInvalidUpstreamResponse
	}
	if s.finish != "length" {
		for _, t := range s.calls {
			if _, ok := toolInput(t.arguments.String()); !ok {
				return errInvalidUpstreamResponse
			}
		}
	}
	status := "completed"
	if s.finish == "length" {
		status = "incomplete"
	}
	output := make([]any, 0, len(s.calls)+1)
	if !s.message && len(s.calls) == 0 {
		if e := s.textDelta(""); e != nil {
			return e
		}
	}
	if s.message {
		text := s.text.String()
		part := s.part(text)
		msg := s.messageItem(status, []any{part})
		if e := s.event("response.output_text.done", responseMap{"output_index": 0, "content_index": 0, "item_id": s.messageID(), "text": text}); e != nil {
			return e
		}
		if e := s.event("response.content_part.done", responseMap{"output_index": 0, "content_index": 0, "item_id": s.messageID(), "part": part}); e != nil {
			return e
		}
		if e := s.event("response.output_item.done", responseMap{"output_index": 0, "item": msg}); e != nil {
			return e
		}
		output = append(output, msg)
	}
	for i, t := range s.calls {
		args := t.arguments.String()
		patch := s.patchTool && t.name == "apply_patch"
		if patch && status == "incomplete" {
			// Never expose a partial JSON wrapper as executable patch text.
			args = ""
		} else if patch {
			var ok bool
			args, ok = patchInput(args)
			if !ok {
				return errInvalidUpstreamResponse
			}
		}
		item := s.toolItem(i, status, args)
		if patch && status == "completed" {
			if e := s.event("response.custom_tool_call_input.delta", responseMap{"output_index": len(output), "item_id": item["id"], "delta": args}); e != nil {
				return e
			}
			if e := s.event("response.custom_tool_call_input.done", responseMap{"output_index": len(output), "item_id": item["id"], "input": args}); e != nil {
				return e
			}
		} else if status == "completed" {
			if e := s.event("response.function_call_arguments.done", responseMap{"output_index": len(output), "item_id": item["id"], "arguments": args}); e != nil {
				return e
			}
		}
		if e := s.event("response.output_item.done", responseMap{"output_index": len(output), "item": item}); e != nil {
			return e
		}
		output = append(output, item)
	}
	result := s.document(status, output)
	if s.stream {
		return s.event("response."+status, responseMap{"response": result})
	}
	s.w.Header().Set("Content-Type", "application/json")
	s.w.Header().Set("Cache-Control", "no-store")
	s.w.WriteHeader(200)
	s.obs.Started = true
	err := jsonEncode(s.w, result)
	if err == nil {
		s.obs.delivered(s.now())
		// 非流式响应一次性到达：在途观测只有最终读数，没有中间速度。
		s.observeProgress()
	}
	return err
}
