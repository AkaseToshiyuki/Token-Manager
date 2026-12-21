package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type TargetPolicy struct {
	// Deprecated: retained for round trips of existing policies. Only the backend enforces image counts.
	MaxImages    int             `json:"max_images,omitempty"`
	MaxVideos    int             `json:"max_videos,omitempty"`
	Tags         []string        `json:"tags,omitempty"`
	Capabilities map[string]bool `json:"capabilities,omitempty"`
}

func validRouteTag(tag string) bool {
	return tag != "" && len(tag) <= 48 && utf8.ValidString(tag) && strings.IndexFunc(tag, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_.", r)
	}) < 0
}

func validCapabilities(values []string) bool {
	seen := map[string]bool{}
	for _, v := range values {
		switch v {
		case "chat_completions", "streaming", "tool_calling", "vision", "video":
		default:
			return false
		}
		if seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}

func validTags(tags []string) bool {
	if len(tags) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, tag := range tags {
		if !validRouteTag(tag) || seen[tag] {
			return false
		}
		seen[tag] = true
	}
	return true
}

func (p TargetPolicy) encode() (string, error) {
	if p.MaxImages < 0 || p.MaxVideos < 0 {
		return "", fmt.Errorf("%w: negative media limit", ErrInvalidInput)
	}
	if !validTags(p.Tags) {
		return "", fmt.Errorf("%w: invalid target tags", ErrInvalidInput)
	}
	for capability := range p.Capabilities {
		if !validCapabilities([]string{capability}) {
			return "", fmt.Errorf("%w: invalid target capability", ErrInvalidInput)
		}
	}
	b, err := json.Marshal(p)
	return string(b), err
}

func includesPolicyValues(have, need []string) bool {
	for _, value := range need {
		if !slices.Contains(have, value) {
			return false
		}
	}
	return true
}

func eligibleByPolicy(target DispatchTarget, r RouteRule) bool {
	if len(r.TargetTags) == 0 && len(r.Capabilities) == 0 && len(r.RequiredCapabilities) == 0 {
		return true
	}
	var policy TargetPolicy
	if target.PolicyJSON != "" && json.Unmarshal([]byte(target.PolicyJSON), &policy) != nil {
		return false
	}
	if !includesPolicyValues(policy.Tags, r.TargetTags) {
		return false
	}
	if len(r.Capabilities) == 0 && len(r.RequiredCapabilities) == 0 {
		return true
	}
	var evidence struct {
		Capabilities map[string]struct{ State string } `json:"capabilities"`
	}
	if target.MetadataJSON != "" {
		_ = json.Unmarshal([]byte(target.MetadataJSON), &evidence)
	}
	for _, capability := range slices.Concat(r.Capabilities, r.RequiredCapabilities) {
		if enabled, ok := policy.Capabilities[capability]; ok {
			if !enabled {
				return false
			}
			continue
		}
		if evidence.Capabilities[capability].State != "supported" {
			return false
		}
	}
	return true
}
