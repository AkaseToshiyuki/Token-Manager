package inference

import (
	"encoding/json"
	"math"

	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
)

type upstreamUsage struct {
	cacheUsageFields
	PromptTokens     *int64 `json:"prompt_tokens"`
	CompletionTokens *int64 `json:"completion_tokens"`
}

func decodeUsage(raw json.RawMessage) (*upstreamUsage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var usage *upstreamUsage
	if json.Unmarshal(raw, &usage) != nil {
		return nil, errInvalidUpstreamResponse
	}
	return usage, nil
}

func (u *upstreamUsage) complete() bool {
	return u != nil && u.PromptTokens != nil && u.CompletionTokens != nil
}

func (usage *upstreamUsage) totals(required bool) (int64, int64, error) {
	if usage == nil {
		if required {
			return 0, 0, errInvalidUpstreamResponse
		}
		return 0, 0, nil
	}
	if usage.PromptTokens != nil && *usage.PromptTokens < 0 || usage.CompletionTokens != nil && *usage.CompletionTokens < 0 {
		return 0, 0, errInvalidUpstreamResponse
	}
	if required && (usage.PromptTokens == nil || usage.CompletionTokens == nil) {
		return 0, 0, errInvalidUpstreamResponse
	}
	var input, output int64
	if usage.PromptTokens != nil {
		input = *usage.PromptTokens
	}
	if usage.CompletionTokens != nil {
		output = *usage.CompletionTokens
	}
	if input > metering.MaximumMeteredTokens || output > metering.MaximumMeteredTokens {
		return 0, 0, errInvalidUpstreamResponse
	}
	return input, output, nil
}

// Keep optional provider fields independent of the canonical token totals used for billing.
type cacheUsageFields struct {
	Details      json.RawMessage `json:"prompt_tokens_details"`
	DeepSeekRead json.RawMessage `json:"prompt_cache_hit_tokens"`
	TopLevelRead json.RawMessage `json:"cached_tokens"`
}

type promptCacheUsage struct {
	read, write *int64
	// Metering clamps over-reported hits. The client gets only validated counts.
	meteredRead *int64
}

// Providers can send prompt details before the final chunk that contains both totals.
type streamPromptUsage struct {
	input int64
	promptCacheUsage
}

func (s *streamPromptUsage) observe(u *upstreamUsage) {
	if u == nil {
		return
	}
	if u.PromptTokens != nil && *u.PromptTokens != s.input {
		s.input = *u.PromptTokens
		s.promptCacheUsage = promptCacheUsage{}
	}
	counts := u.counts(s.input)
	if counts.meteredRead != nil {
		s.meteredRead = counts.meteredRead
		s.read = counts.read
	}
	if counts.write != nil {
		s.write = counts.write
	}
}

func (u *upstreamUsage) cachedReadTokens(prompt int64) int64 {
	if u == nil {
		return 0
	}
	return u.counts(prompt).cachedRead()
}

func (c promptCacheUsage) cachedRead() int64 {
	if c.meteredRead == nil {
		return 0
	}
	return *c.meteredRead
}

func cacheCount(raw json.RawMessage, limit int64) *int64 {
	var n *int64
	if len(raw) == 0 || json.Unmarshal(raw, &n) != nil || n == nil || *n < 0 || *n > limit {
		return nil
	}
	return n
}

func (f cacheUsageFields) counts(prompt int64) promptCacheUsage {
	var details struct {
		Read    json.RawMessage `json:"cached_tokens"`
		Write   json.RawMessage `json:"cache_write_tokens"`
		Created json.RawMessage `json:"created_cache_tokens"`
	}
	if len(f.Details) > 0 && json.Unmarshal(f.Details, &details) != nil {
		return promptCacheUsage{}
	}
	var counts promptCacheUsage
	for _, field := range []json.RawMessage{details.Read, f.DeepSeekRead, f.TopLevelRead} {
		if len(field) > 0 && string(field) != "null" {
			if read := cacheCount(field, math.MaxInt64); read != nil {
				if *read <= prompt {
					counts.read = read
				} else {
					*read = prompt
				}
				counts.meteredRead = read
			}
			break
		}
	}
	if counts.read != nil {
		prompt -= *counts.read
	}
	write := details.Write
	if len(write) == 0 || string(write) == "null" {
		write = details.Created
	}
	counts.write = cacheCount(write, prompt)
	return counts
}

func (c promptCacheUsage) messagesUsage(input, output int64) map[string]int64 {
	usage := map[string]int64{"output_tokens": output}
	if c.read != nil && *c.read <= input {
		usage["cache_read_input_tokens"] = *c.read
		input -= *c.read
	}
	if c.write != nil && *c.write <= input {
		usage["cache_creation_input_tokens"] = *c.write
		input -= *c.write
	}
	usage["input_tokens"] = input
	return usage
}

// Add compatible counter names without discarding the provider's own fields.
func (f cacheUsageFields) canonicalChatUsage(raw json.RawMessage, prompt int64) json.RawMessage {
	if len(f.DeepSeekRead) == 0 && len(f.TopLevelRead) == 0 && len(f.Details) == 0 {
		return raw
	}
	details := map[string]json.RawMessage{}
	if len(f.Details) > 0 && string(f.Details) != "null" {
		if json.Unmarshal(f.Details, &details) != nil {
			return raw
		}
	}
	counts := f.counts(prompt)
	changed := false
	for key, count := range map[string]*int64{"cached_tokens": counts.read, "cache_write_tokens": counts.write} {
		if v := details[key]; count != nil && (len(v) == 0 || string(v) == "null") {
			details[key], _ = json.Marshal(*count)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	obj["prompt_tokens_details"], _ = json.Marshal(details)
	normalized, _ := json.Marshal(obj)
	return normalized
}
