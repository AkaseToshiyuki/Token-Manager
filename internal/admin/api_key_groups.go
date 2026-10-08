package admin

import (
	"errors"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
)

func (h *handler) registerAPIKeyGroupRoutes(mux *http.ServeMux) {
	const root = "/api/admin/v1/api-key-groups"
	mux.HandleFunc("GET "+root, h.listAPIKeyGroups)
	mux.HandleFunc("POST "+root, h.createAPIKeyGroup)
	mux.HandleFunc("PATCH "+root+"/{id}", h.patchAPIKeyGroup)
	mux.HandleFunc("DELETE "+root+"/{id}", h.deleteAPIKeyGroup)
	mux.HandleFunc("PUT "+root+"/{id}/members", h.setAPIKeyGroupMembers)
	mux.HandleFunc("PATCH "+root+"/{id}/limits", h.applyAPIKeyGroupLimits)
	registerBackendMethodFallbacks(mux, root, "GET, POST", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, root+"/{id}", "PATCH, DELETE", http.MethodPatch, http.MethodDelete)
	registerBackendMethodFallbacks(mux, root+"/{id}/members", "PUT", http.MethodPut)
	registerBackendMethodFallbacks(mux, root+"/{id}/limits", "PATCH", http.MethodPatch)
}

func (h *handler) listAPIKeyGroups(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorizeOwnerRead(r); err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	if r.URL.RawQuery != "" {
		h.writeAPIKeyGroupError(w, apikey.ErrInvalidInput)
		return
	}
	groups, err := h.apiKeys.ListGroups(r.Context())
	if err != nil {
		h.writeAPIKeyGroupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": groups})
}

// authorizeGroupWrite keeps every mutation on the same Owner/CSRF boundary.
func (h *handler) authorizeGroupWrite(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	user, err := h.authorizeOwnerMutation(r)
	if err != nil {
		h.writeAPIKeyAuthError(w, err)
		return r, false
	}
	if r.URL.RawQuery != "" {
		h.writeAPIKeyGroupError(w, apikey.ErrInvalidInput)
		return r, false
	}
	ctx, err := apiKeyAuditContext(r, user)
	if err != nil {
		h.writeAPIKeyGroupError(w, err)
		return r, false
	}
	return r.WithContext(ctx), true
}

func (h *handler) createAPIKeyGroup(w http.ResponseWriter, r *http.Request) {
	r, ok := h.authorizeGroupWrite(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if !h.decodeJSON(w, r, &body) {
		return
	}
	g, err := h.apiKeys.CreateGroup(r.Context(), body.Name)
	if err != nil {
		h.writeAPIKeyGroupError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (h *handler) patchAPIKeyGroup(w http.ResponseWriter, r *http.Request) {
	r, ok := h.authorizeGroupWrite(w, r)
	if !ok {
		return
	}
	var body struct {
		Revision int64  `json:"revision"`
		Name     string `json:"name"`
	}
	if !h.decodeJSON(w, r, &body) {
		return
	}
	g, err := h.apiKeys.RenameGroup(r.Context(), r.PathValue("id"), body.Revision, body.Name)
	if err != nil {
		h.writeAPIKeyGroupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (h *handler) deleteAPIKeyGroup(w http.ResponseWriter, r *http.Request) {
	r, ok := h.authorizeGroupWrite(w, r)
	if !ok {
		return
	}
	var body revisionRequest
	if !h.decodeJSON(w, r, &body) {
		return
	}
	if err := h.apiKeys.DeleteGroup(r.Context(), r.PathValue("id"), body.Revision); err != nil {
		h.writeAPIKeyGroupError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) setAPIKeyGroupMembers(w http.ResponseWriter, r *http.Request) {
	r, ok := h.authorizeGroupWrite(w, r)
	if !ok {
		return
	}
	var body struct {
		Revision  int64    `json:"revision"`
		MemberIDs []string `json:"member_ids"`
	}
	if !h.decodeJSON(w, r, &body) {
		return
	}
	g, err := h.apiKeys.SetGroupMembers(r.Context(), r.PathValue("id"), body.Revision, body.MemberIDs)
	if err != nil {
		h.writeAPIKeyGroupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

func (h *handler) applyAPIKeyGroupLimits(w http.ResponseWriter, r *http.Request) {
	r, ok := h.authorizeGroupWrite(w, r)
	if !ok {
		return
	}
	var body struct {
		Revision int64              `json:"revision"`
		Limits   apikey.LimitsPatch `json:"limits"`
	}
	if !h.decodeJSON(w, r, &body) {
		return
	}
	g, count, err := h.apiKeys.ApplyGroupLimits(r.Context(), r.PathValue("id"), body.Revision, body.Limits)
	if err != nil {
		h.writeAPIKeyGroupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"group": g, "updated_keys": count})
}

func (h *handler) writeAPIKeyGroupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, apikey.ErrGroupNotFound):
		writeError(w, http.StatusNotFound, "api_key_group_not_found", "分组不存在")
	case errors.Is(err, apikey.ErrGroupMembership):
		writeError(w, http.StatusConflict, "group_membership_conflict", "Key 已属于其他分组，请先移出原组")
	case errors.Is(err, apikey.ErrConflict):
		writeError(w, http.StatusConflict, "resource_conflict", "分组名称已存在或达到数量上限")
	case errors.Is(err, apikey.ErrRevisionConflict):
		writeError(w, http.StatusConflict, "revision_conflict", "分组已被修改，请刷新后重试")
	default:
		h.writeAPIKeyError(w, err)
	}
}
