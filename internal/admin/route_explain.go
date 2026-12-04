package admin

import (
	"errors"
	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"net/http"
	"slices"
	"time"
)

func (h *handler) explainRouting(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorizeOwnerMutation(r); err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	var input catalog.RouteRequest
	if !h.decodeJSON(w, r, &input) {
		return
	}
	if !input.ValidCapabilities() || input.KeyID == "" || input.Protocol == "" || input.Endpoint == "" || input.EstimatedTokens < 0 || !catalog.ValidRouteProtocol(input.Protocol, input.Endpoint) {
		writeError(w, 400, "validation_failed", "试算参数无效")
		return
	}
	if !slices.Contains(input.Capabilities, "chat_completions") {
		input.Capabilities = append(input.Capabilities, "chat_completions")
	}
	type target struct {
		ID    string `json:"id"`
		Limit int    `json:"max_concurrency"`
	}
	type report struct {
		Reason  string   `json:"reason"`
		Rule    int      `json:"rule"`
		Targets []target `json:"targets"`
	}
	result := report{Targets: []target{}}
	key, err := h.apiKeys.Get(r.Context(), input.KeyID)
	if err != nil {
		h.writeAPIKeyError(w, err)
		return
	}
	model, err := h.catalog.GetLogicalModel(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeLogicalModelError(w, err)
		return
	}
	if key.Paused || key.ExpiresAt != nil && *key.ExpiresAt <= time.Now().UnixMilli() || !slices.Contains(key.Scopes, apikey.Scope(input.Protocol)) || !slices.Contains(key.ModelGrants, model.ID) {
		result.Reason = "key_ineligible"
		writeJSON(w, 200, result)
		return
	}
	input.KeyGroup, err = h.apiKeys.KeyGroup(r.Context(), input.KeyID)
	if err != nil {
		h.writeAPIKeyError(w, err)
		return
	}
	dispatch, err := h.catalog.GetDispatchModel(r.Context(), model.Name, key.ModelGrants)
	if err == nil {
		dispatch, result.Rule, err = dispatch.ResolveRules(input)
	}
	if errors.Is(err, catalog.ErrVisionUnavailable) || errors.Is(err, catalog.ErrLogicalModelUnavailable) || errors.Is(err, catalog.ErrLogicalModelNotFound) {
		result.Reason = "no_targets"
		writeJSON(w, 200, result)
		return
	}
	if err != nil {
		h.writeLogicalModelError(w, err)
		return
	}
	for _, t := range dispatch.Targets {
		result.Targets = append(result.Targets, target{t.PhysicalModelID, t.MaxConcurrency})
	}
	result.Reason = "eligible"
	writeJSON(w, 200, result)
}
