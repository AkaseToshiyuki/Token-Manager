package inference

import (
	"bytes"
	"encoding/json"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"io"
	"mime"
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
func wireArray(raw []byte, limit int) ([]json.RawMessage, bool) {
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
	items, ok := wireArray(raw, maximumMessages)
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
			items, ok := wireArray(a, 0)
			if !ok || len(items) != 0 {
				return nil, false
			}
		}
		s := wireString(p["text"])
		parts = append(parts, userPart{Type: "text", Text: &s})
	}
	// A single string is more interoperable with text-only local chat templates.
	if len(parts) == 1 && parts[0].Text != nil {
		v, _ := json.Marshal(*parts[0].Text)
		return v, true
	}
	v, _ := json.Marshal(parts)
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
		items, ok := wireArray(a, 1)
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
		items, ok := wireArray(tools, maxToolCalls)
		if !ok {
			return bad()
		}
		for _, item := range items {
			t, ok := wireObject(item, "type", "name", "description", "parameters", "strict")
			if !ok || wireString(t["type"]) != "function" {
				return bad()
			}
			delete(t, "type")
			v, _ := json.Marshal(t)
			var f functionDefinition
			if !strictValue(v, &f) {
				return bad()
			}
			c.Tools = append(c.Tools, chatTool{Type: "function", Function: f})
		}
	}
	c.ToolChoice = o["tool_choice"]
	if a := c.ToolChoice; object(a) {
		t, ok := wireObject(a, "type", "name")
		if !ok || wireString(t["type"]) != "function" {
			return bad()
		}
		v, _ := json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": wireString(t["name"])}})
		c.ToolChoice = v
	}
	if len(c.Tools) == 0 && wireString(c.ToolChoice) == "auto" {
		c.ToolChoice = nil
	}
	input := o["input"]
	if len(input) > 0 && input[0] == '"' {
		c.Messages = append(c.Messages, chatMessage{Role: "user", Content: input})
	} else {
		items, ok := wireArray(input, maximumMessages)
		if !ok || len(items) == 0 {
			return bad()
		}
		seen := map[string]bool{}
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
				m, ok := wireObject(item, "id", "type", "role", "content", "status")
				if !ok {
					return bad()
				}
				role := wireString(m["role"])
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
			case "function_call":
				m, ok := wireObject(item, "id", "type", "name", "call_id", "arguments", "status")
				if !ok {
					return bad()
				}
				id, name, args := wireString(m["call_id"]), wireString(m["name"]), wireString(m["arguments"])
				if !toolID(id) || seen[id] || !validMessageName(name) || len(pending) >= maxToolCalls {
					return bad()
				}
				if _, ok := toolInput(args); !ok {
					return bad()
				}
				if st := m["status"]; st != nil && wireString(st) != "completed" {
					return bad()
				}
				seen[id] = true
				pending = append(pending, chatToolCall{Type: "function", ID: id, Function: functionCall{Name: name, Arguments: args}})
			case "function_call_output":
				flush()
				m, ok := wireObject(item, "id", "type", "call_id", "output", "status")
				if !ok {
					return bad()
				}
				if st := m["status"]; st != nil && wireString(st) != "completed" {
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
	if validateChatRequest(&c) != nil || len(raw)-c.media.encodedBytes > maximumChatRequestBytes {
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
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	bad := func() {
		writeChatError(w, 400, "validation_failed", "Unsupported Responses request: use stateless input, full history and client function tools.")
	}
	if e != nil || media != "application/json" || r.URL.RawQuery != "" || r.Header.Get("Content-Encoding") != "" || r.Body == nil {
		bad()
		return
	}
	at := s.now()
	raw, e := io.ReadAll(io.LimitReader(r.Body, maximumVisionRequestBytes+1))
	defer clear(raw)
	if e != nil || len(raw) == 0 || len(raw) > maximumVisionRequestBytes {
		bad()
		return
	}
	c, stream, e := translateResponses(raw)
	if e != nil {
		bad()
		return
	}
	s.proxyInference(w, r, p, c.Model, estimatedChatWork(c, len(raw)), estimatedChatTokens(c, len(raw)), at, metering.ProtocolOpenAI, metering.EndpointResponses, stream, c.usesTools(), c.media, sessionAffinity(r, p.APIKeyID, c),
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
