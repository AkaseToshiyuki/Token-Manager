package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type RouteRule struct {
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
	KeyGroup             string   `json:"key_group,omitempty"`
	Capabilities         []string `json:"capabilities,omitempty"`
	TargetTags           []string `json:"target_tags,omitempty"`
	KeyID                string   `json:"key_id,omitempty"`
	Protocol             string   `json:"protocol,omitempty"`
	Endpoint             string   `json:"endpoint,omitempty"`
	MinTokens            int64    `json:"min_tokens,omitempty"`
	MaxTokens            int64    `json:"max_tokens,omitempty"`
	TargetIDs            []string `json:"target_ids"`
}

type RouteRequest struct {
	ImageCount      int      `json:"image_count,omitempty"`
	VideoCount      int      `json:"video_count,omitempty"`
	KeyGroup        string   `json:"-"`
	Capabilities    []string `json:"capabilities,omitempty"`
	KeyID           string   `json:"key_id"`
	Protocol        string   `json:"protocol"`
	Endpoint        string   `json:"endpoint"`
	EstimatedTokens int64    `json:"estimated_tokens"`
}

func (r RouteRequest) ValidCapabilities() bool {
	return r.ImageCount >= 0 && r.VideoCount >= 0 && validCapabilities(r.Capabilities)
}

func ValidRouteProtocol(protocol, endpoint string) bool {
	switch endpoint {
	case "chat_completions", "responses":
		return protocol == "" || protocol == "openai"
	case "messages":
		return protocol == "" || protocol == "claude"
	case "":
		return protocol == "" || protocol == "openai" || protocol == "claude"
	}
	return false
}

func encodeRules(rules []RouteRule, targets []RouteTargetInput) (string, error) {
	if len(rules) == 0 {
		return "[]", nil
	}
	if len(rules) > 32 {
		return "", fmt.Errorf("%w: too many routing rules", ErrInvalidInput)
	}
	pool := make(map[string]bool, len(targets))
	for _, t := range targets {
		pool[t.PhysicalModelID] = true
	}
	for i, r := range rules {
		if !validTags(r.TargetTags) || !validCapabilities(r.Capabilities) || !validCapabilities(r.RequiredCapabilities) || len(r.KeyGroup) > 128 || strings.TrimSpace(r.KeyGroup) != r.KeyGroup || !ValidRouteProtocol(r.Protocol, r.Endpoint) || len(r.KeyID) > 128 || strings.TrimSpace(r.KeyID) != r.KeyID ||
			r.MinTokens < 0 || r.MaxTokens < 0 || r.MaxTokens > 0 && r.MinTokens > r.MaxTokens || (len(r.TargetIDs) == 0 && len(r.TargetTags) == 0 && len(r.Capabilities) == 0 && len(r.RequiredCapabilities) == 0) ||
			i < len(rules)-1 && r.Protocol == "" && r.Endpoint == "" && r.KeyID == "" && r.KeyGroup == "" && len(r.Capabilities) == 0 && r.MinTokens == 0 && r.MaxTokens == 0 {
			return "", fmt.Errorf("%w: invalid routing rule %d", ErrInvalidInput, i+1)
		}
		seen := map[string]bool{}
		for _, id := range r.TargetIDs {
			if !pool[id] || seen[id] {
				return "", fmt.Errorf("%w: invalid routing target at rule %d", ErrInvalidInput, i+1)
			}
			seen[id] = true
		}
	}
	encoded, err := json.Marshal(rules)
	if err != nil || len(encoded) > 8192 {
		return "", fmt.Errorf("%w: invalid rule size", ErrInvalidInput)
	}
	return string(encoded), nil
}

// ResolveRules filters the already authorized and healthy pool. A matched
// empty pool stays unavailable even when another unmatched target is healthy.
func (model DispatchModel) ResolveRules(input RouteRequest) (DispatchModel, int, error) {
	for _, media := range []struct {
		name        string
		count       int
		unavailable error
	}{
		{"vision", input.ImageCount, ErrVisionUnavailable}, {"video", input.VideoCount, ErrVideoUnavailable},
	} {
		if media.count == 0 && !slices.Contains(input.Capabilities, media.name) {
			continue
		}
		if !slices.Contains(input.Capabilities, media.name) {
			input.Capabilities = append(slices.Clone(input.Capabilities), media.name)
		}
		var eligible []DispatchTarget
		for _, target := range model.Targets {
			if eligibleByPolicy(target, RouteRule{RequiredCapabilities: []string{media.name}}) {
				eligible = append(eligible, target)
			}
		}
		model.Targets = eligible
		if len(eligible) == 0 {
			return model, 0, media.unavailable
		}
	}
	for i, r := range model.Rules {
		if r.KeyGroup != "" && r.KeyGroup != input.KeyGroup || !includesPolicyValues(input.Capabilities, r.Capabilities) || r.KeyID != "" && r.KeyID != input.KeyID || r.Protocol != "" && r.Protocol != input.Protocol || r.Endpoint != "" && r.Endpoint != input.Endpoint ||
			input.EstimatedTokens < r.MinTokens || r.MaxTokens > 0 && input.EstimatedTokens > r.MaxTokens {
			continue
		}
		eligible := make([]DispatchTarget, 0, len(model.Targets))
		for _, t := range model.Targets {
			if (len(r.TargetIDs) == 0 || slices.Contains(r.TargetIDs, t.PhysicalModelID)) && eligibleByPolicy(t, r) {
				eligible = append(eligible, t)
			}
		}
		model.Targets = eligible
		if len(eligible) == 0 {
			return model, i + 1, ErrLogicalModelUnavailable
		}
		return model.withMediaLimits(input, i+1)
	}
	return model.withMediaLimits(input, 0)
}

// Apply the matched route's limits before scheduling, including on lease refresh.
func (model DispatchModel) withMediaLimits(input RouteRequest, rule int) (DispatchModel, int, error) {
	if input.ImageCount == 0 && input.VideoCount == 0 {
		return model, rule, nil
	}
	var eligible []DispatchTarget
	var acceptsImageCount bool
	for _, t := range model.Targets {
		var policy TargetPolicy
		if t.PolicyJSON != "" && json.Unmarshal([]byte(t.PolicyJSON), &policy) != nil {
			continue
		}
		if policy.MaxImages == 0 {
			policy.MaxImages = 16
		}
		if policy.MaxVideos == 0 {
			policy.MaxVideos = 1
		}
		if input.ImageCount > policy.MaxImages {
			continue
		}
		acceptsImageCount = true
		if input.VideoCount <= policy.MaxVideos {
			eligible = append(eligible, t)
		}
	}
	model.Targets = eligible
	if len(eligible) > 0 {
		return model, rule, nil
	}
	if !acceptsImageCount {
		return model, rule, ErrImageLimit
	}
	return model, rule, ErrVideoLimit
}
