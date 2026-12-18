package inference

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
)

type responseToolName struct{ namespace, name string }

// Preserve readable names for local templates. The length prefix makes the
// pair unambiguous even when both components contain underscores.
func (n responseToolName) upstream() string {
	if n.namespace == "" {
		return n.name
	}
	label := fmt.Sprintf("ns%d_%s_%s", len(n.namespace), n.namespace, n.name)
	if len(label) <= maximumMessageNameBytes {
		return label
	}
	digest := sha256.Sum256([]byte(label))
	return fmt.Sprintf("ns_%x_%s", digest[:12], n.name[:min(30, len(n.name))])
}

func addResponseFunction(c *chatRequest, raw json.RawMessage, ns string) bool {
	t, ok := wireObject(raw, "type", "name", "description", "parameters", "strict")
	if !ok || wireString(t["type"]) != "function" || len(c.Tools) >= maxToolCalls {
		return false
	}
	delete(t, "type")
	v, _ := json.Marshal(t)
	var f functionDefinition
	if !strictValue(v, &f) || !validMessageName(f.Name) {
		return false
	}
	if ns != "" {
		original := responseToolName{ns, f.Name}
		f.Name = original.upstream()
		if c.responseNames == nil {
			c.responseNames = map[string]responseToolName{}
		}
		c.responseNames[f.Name] = original
	}
	c.Tools = append(c.Tools, chatTool{Type: "function", Function: f})
	return true
}

func addResponseTool(c *chatRequest, raw json.RawMessage) bool {
	var tag struct{ Type string }
	if json.Unmarshal(raw, &tag) != nil {
		return false
	}
	if tag.Type == "custom" {
		return addPatchTool(c, raw)
	}
	if tag.Type != "namespace" {
		return addResponseFunction(c, raw, "")
	}
	t, ok := wireObject(raw, "type", "name", "description", "tools")
	ns := wireString(t["name"])
	if !ok || !validMessageName(ns) {
		return false
	}
	if d := t["description"]; d != nil && d[0] != '"' {
		return false
	}
	children, ok := wireArray(t["tools"], maxToolCalls-len(c.Tools))
	if !ok || len(children) == 0 {
		return false
	}
	for _, child := range children {
		if !addResponseFunction(c, child, ns) {
			return false
		}
	}
	return true
}

// Only the client-side Codex patch tool has a known free-form contract.
// Never run client grammars or execute the resulting patch here.
func addPatchTool(c *chatRequest, raw json.RawMessage) bool {
	t, ok := wireObject(raw, "type", "name", "description", "format")
	if !ok || wireString(t["name"]) != "apply_patch" || c.patchTool {
		return false
	}
	grammar, ok := wireObject(t["format"], "type", "syntax", "definition")
	if !ok || wireString(grammar["type"]) != "grammar" || wireString(grammar["syntax"]) != "lark" || wireString(grammar["definition"]) == "" {
		return false
	}
	c.patchTool = true
	c.Tools = append(c.Tools, chatTool{Type: "function", Function: functionDefinition{
		Name:        "apply_patch",
		Description: wireString(t["description"]) + " Supply the patch as input, beginning with *** Begin Patch and ending with *** End Patch.\n" + wireString(grammar["definition"]),
		Parameters:  json.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}},"required":["input"],"additionalProperties":false}`),
	}})
	return true
}

func patchInput(args string) (string, bool) {
	raw := []byte(args)
	if uniqueWireJSON(raw) != nil {
		return "", false
	}
	o, ok := wireObject(raw, "input")
	patch := wireString(o["input"])
	return patch, ok && strings.HasPrefix(patch, "*** Begin Patch\n") && strings.HasSuffix(strings.TrimSpace(patch), "\n*** End Patch")
}
