package inference

import (
	"bytes"
	"encoding/json"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type responseFields = map[string]json.RawMessage

func wireObject(raw []byte, keys ...string) (responseFields, bool) {
	var o responseFields
	if !object(raw) || json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	for k := range o {
		if !slices.Contains(keys, k) {
			return nil, false
		}
	}
	return o, true
}
func wireString(raw []byte) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}
func wireArray(raw []byte) ([]json.RawMessage, bool) {
	var items []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	return items, true
}

// Empty annotations and single-choice fields have protocol-specific cardinality.
func boundedWireArray(raw []byte, limit int) ([]json.RawMessage, bool) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err := d.Token(); err != nil {
		return nil, false
	}
	var a []json.RawMessage
	for d.More() {
		var item json.RawMessage
		if len(a) >= limit || d.Decode(&item) != nil {
			return nil, false
		}
		a = append(a, item)
	}
	return a, true // the caller has checked the whole document for syntax, depth and duplicate keys
}
func responseText(raw json.RawMessage, role string) (json.RawMessage, bool) {
	if len(raw) > 0 && raw[0] == '"' {
		return raw, true
	}
	items, ok := wireArray(raw)
	if !ok || len(items) == 0 {
		return nil, false
	}
	parts := make([]userPart, 0, len(items))
	for _, i := range items {
		if role == "user" || role == "tool" {
			if img, ok := wireObject(i, "type", "image_url", "detail"); ok && wireString(img["type"]) == "input_image" {
				var detail string
				if v := img["detail"]; v != nil && (v[0] != '"' || json.Unmarshal(v, &detail) != nil) {
					return nil, false
				}
				parts = append(parts, userPart{Type: "image_url", Image: &imageInput{URL: wireString(img["image_url"]), Detail: detail}})
				continue
			}
		}
		p, ok := wireObject(i, "type", "text", "annotations")
		typ := wireString(p["type"])
		if !ok || (typ != "input_text" && !(typ == "output_text" && role == "assistant")) || len(p["text"]) == 0 || p["text"][0] != '"' {
			return nil, false
		}
		if a, exists := p["annotations"]; exists {
			items, ok := boundedWireArray(a, 0)
			if !ok || len(items) != 0 {
				return nil, false
			}
		}
		s := wireString(p["text"])
		parts = append(parts, userPart{Type: "text", Text: &s})
	}
	// A single string is more interoperable with text-only local chat templates.
	if len(parts) == 1 && parts[0].Text != nil {
		v, _ := marshalUpstreamJSON(*parts[0].Text)
		return v, true
	}
	v, _ := marshalUpstreamJSON(parts)
	return v, true
}

func translateResponses(raw []byte) (chatRequest, bool, error) {
	bad := func() (chatRequest, bool, error) { return chatRequest{}, false, errInvalidChatRequest }
	if !utf8.Valid(raw) || walkJSON(raw, shapeRequest) != nil {
		return bad()
	}
	o, ok := wireObject(bytes.TrimSpace(raw), "model", "input", "instructions", "tools", "tool_choice", "parallel_tool_calls", "reasoning", "include", "stream", "store", "max_output_tokens", "temperature", "top_p", "prompt_cache_key", "client_metadata", "text")
	if !ok {
		return bad()
	}
	// These are caller-side transport hints, never credentials or upstream metadata.
	if a := o["prompt_cache_key"]; a != nil && (a[0] != '"' || len(a) > 512) {
		return bad()
	}
	if a := o["client_metadata"]; a != nil && !object(a) {
		return bad()
	}
	if a := o["store"]; a != nil && string(a) != "false" {
		return bad()
	}
	var effort string
	if a := o["reasoning"]; a != nil {
		r, ok := wireObject(a, "summary", "effort")
		if !ok || (r["summary"] != nil && wireString(r["summary"]) != "none") || (r["effort"] != nil && wireString(r["effort"]) == "") {
			return bad()
		}
		effort = wireString(r["effort"])
	}
	if a := o["include"]; a != nil {
		items, ok := boundedWireArray(a, 1)
		if !ok || len(items) > 0 && wireString(items[0]) != "reasoning.encrypted_content" {
			return bad()
		}
	}
	if a := o["text"]; a != nil {
		v, ok := wireObject(a, "format")
		if !ok {
			return bad()
		}
		if f := v["format"]; f != nil {
			format, ok := wireObject(f, "type")
			if !ok || wireString(format["type"]) != "text" {
				return bad()
			}
		}
	}
	var stream bool
	if a := o["stream"]; a != nil && string(a) != "true" && string(a) != "false" {
		return bad()
	} else {
		stream = string(a) == "true"
	}
	noStore := false
	c := chatRequest{ReasoningEffort: effort, PromptCacheKey: wireString(o["prompt_cache_key"]), Model: wireString(o["model"]), Stream: true, Store: &noStore, StreamOptions: &streamOptions{IncludeUsage: true}}
	for k, d := range map[string]any{"max_output_tokens": &c.MaxTokens, "temperature": &c.Temperature, "top_p": &c.TopP, "parallel_tool_calls": &c.ParallelToolCalls} {
		if v := o[k]; v != nil && json.Unmarshal(v, d) != nil {
			return bad()
		}
	}
	if a := o["instructions"]; a != nil {
		if a[0] != '"' {
			return bad()
		}
		c.Messages = append(c.Messages, chatMessage{Role: "system", Content: a})
	}
	if tools := o["tools"]; tools != nil {
		items, ok := wireArray(tools)
		if !ok {
			return bad()
		}
		for _, item := range items {
			if !addResponseTool(&c, item) {
				return bad()
			}
		}
	}
	c.ToolChoice = o["tool_choice"]
	if a := c.ToolChoice; object(a) {
		t, ok := wireObject(a, "type", "name", "namespace")
		if !ok || wireString(t["type"]) != "function" && !(c.patchTool && wireString(t["type"]) == "custom" && wireString(t["name"]) == "apply_patch" && t["namespace"] == nil) {
			return bad()
		}
		choice := responseToolName{wireString(t["namespace"]), wireString(t["name"])}
		if !validMessageName(choice.name) || (t["namespace"] != nil && !validMessageName(choice.namespace)) {
			return bad()
		}
		if mapped, exists := c.responseNames[choice.upstream()]; (exists || choice.namespace != "") && mapped != choice {
			return bad()
		}
		v, _ := marshalUpstreamJSON(map[string]any{"type": "function", "function": map[string]string{"name": choice.upstream()}})
		c.ToolChoice = v
	}
	if len(c.Tools) == 0 && wireString(c.ToolChoice) == "auto" {
		c.ToolChoice = nil
	}
	input := o["input"]
	if len(input) > 0 && input[0] == '"' {
		c.Messages = append(c.Messages, chatMessage{Role: "user", Content: input})
	} else {
		items, ok := wireArray(input)
		if !ok || len(items) == 0 {
			return bad()
		}
		seen := map[string]string{}
		var pending []chatToolCall
		flush := func() {
			if len(pending) > 0 {
				c.Messages = append(c.Messages, chatMessage{Role: "assistant", Content: json.RawMessage("null"), ToolCalls: pending})
				pending = nil
			}
		}
		for _, item := range items {
			var tag struct{ Type string }
			if json.Unmarshal(item, &tag) != nil {
				return bad()
			}
			switch tag.Type {
			case "", "message":
				flush()
				m, ok := wireObject(item, "id", "type", "role", "content", "status", "phase")
				if !ok {
					return bad()
				}
				role := wireString(m["role"])
				if phase := m["phase"]; phase != nil && string(phase) != "null" && (role != "assistant" || !slices.Contains([]string{"commentary", "final_answer"}, wireString(phase))) {
					return bad()
				}
				if !slices.Contains([]string{"developer", "system", "user", "assistant"}, role) {
					return bad()
				}
				if st := m["status"]; st != nil && wireString(st) != "completed" {
					return bad()
				}
				content, ok := responseText(m["content"], role)
				if !ok {
					return bad()
				}
				c.Messages = append(c.Messages, chatMessage{Role: role, Content: content})
			case "function_call", "custom_tool_call":
				argKey := "arguments"
				if tag.Type == "custom_tool_call" {
					argKey = "input"
				}
				m, ok := wireObject(item, "id", "type", "name", "namespace", "call_id", argKey, "status")
				if !ok {
					return bad()
				}
				id, name, args := wireString(m["call_id"]), wireString(m["name"]), wireString(m["arguments"])
				if !toolID(id) || seen[id] != "" || !validMessageName(name) {
					return bad()
				}
				if tag.Type == "custom_tool_call" {
					if name != "apply_patch" || m["namespace"] != nil || wireString(m["input"]) == "" {
						return bad()
					}
					encoded, _ := marshalUpstreamJSON(map[string]string{"input": wireString(m["input"])})
					args = string(encoded)
				}
				if ns, exists := m["namespace"]; exists && string(ns) != "null" {
					if !validMessageName(wireString(ns)) {
						return bad()
					}
					name = responseToolName{wireString(ns), name}.upstream()
				}
				if _, ok := toolInput(args); !ok {
					return bad()
				}
				if st := m["status"]; st != nil && wireString(st) != "completed" {
					return bad()
				}
				seen[id] = tag.Type
				pending = append(pending, chatToolCall{Type: "function", ID: id, Function: functionCall{Name: name, Arguments: args}})
			case "function_call_output", "custom_tool_call_output":
				flush()
				m, ok := wireObject(item, "id", "type", "call_id", "output", "status")
				if !ok {
					return bad()
				}
				if st := m["status"]; st != nil && wireString(st) != "completed" {
					return bad()
				}
				if seen[wireString(m["call_id"])]+"_output" != tag.Type {
					return bad()
				}
				content, ok := responseText(m["output"], "tool")
				if !ok {
					return bad()
				}
				c.Messages = append(c.Messages, chatMessage{Role: "tool", Content: content, ToolCallID: wireString(m["call_id"])})
			default:
				return bad()
			}
		}
		flush()
	}
	c.Messages = projectToolMedia(c.Messages)
	if validateChatRequest(&c) != nil {
		return bad()
	}
	return c, stream, nil
}

func (s *Service) ServeResponses(w http.ResponseWriter, r *http.Request, p apikey.Principal) {
	w.Header().Set("Cache-Control", "no-store")
	if s == nil || s.now == nil || s.catalog == nil || s.broker == nil || s.quota == nil {
		writeChatError(w, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
		return
	}
	bad := func(err error) {
		status, code, message := s.requestFailure(r, err, "Unsupported Responses request: use stateless input, full history and client function tools.")
		writeChatError(w, status, code, message)
	}
	at := s.now()
	raw, e := readInferenceBody(r)
	if e != nil {
		bad(e)
		return
	}
	c, stream, e := translateResponses(raw)
	clear(raw)
	if e != nil {
		bad(e)
		return
	}
	s.proxyInference(w, r, p, c.Model, estimatedChatWork(c, len(raw)), estimatedChatTokens(c, len(raw)), at, metering.ProtocolOpenAI, metering.EndpointResponses, stream, c.usesTools(), &c, sessionAffinity(r, p.APIKeyID, c),
		func(t catalog.DispatchTarget) ([]byte, error) {
			return rewriteThinkingChat(c, t, r.UserAgent())
		},
		func(w http.ResponseWriter, u upstreamhttp.StreamingResponse, model string, now func() time.Time, track *InflightRecord) (responseObservation, error) {
			return forwardResponses(w, u, model, stream, c, now, track)
		},
		func(w http.ResponseWriter, _ *http.Request, status int, code, msg string) {
			writeChatError(w, status, code, msg)
		})
}
