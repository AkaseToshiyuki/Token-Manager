package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
)

var errOwnerRequired = errors.New("Owner role required")

type apiKeyLimitsRequest struct {
	MaxConcurrency    *int64 `json:"max_concurrency"`
	RequestsPerMinute *int64 `json:"requests_per_minute"`
	TokensPerMinute   *int64 `json:"tokens_per_minute"`
	DailyTokenLimit   *int64 `json:"daily_token_limit"`
	MonthlyTokenLimit *int64 `json:"monthly_token_limit"`
}

type createAPIKeyRequest struct {
	Name        string              `json:"name"`
	Priority    int                 `json:"priority"`
	Scopes      []apikey.Scope      `json:"scopes"`
	ModelGrants []string            `json:"model_grants"`
	ExpiresAt   *int64              `json:"expires_at"`
	Limits      apiKeyLimitsRequest `json:"limits"`
}

type patchAPIKeyRequest struct {
	Revision     int64
	Name         *string
	Priority     *int
	Scopes       *[]apikey.Scope
	ModelGrants  *[]string
	ExpiresAt    *int64
	ExpiresAtSet bool
	Limits       *apiKeyLimitsRequest
}

func (request *patchAPIKeyRequest) UnmarshalJSON(document []byte) error {
	type wirePatch struct {
		Revision    int64                `json:"revision"`
		Name        *string              `json:"name,omitempty"`
		Priority    *int                 `json:"priority,omitempty"`
		Scopes      *[]apikey.Scope      `json:"scopes,omitempty"`
		ModelGrants *[]string            `json:"model_grants,omitempty"`
		ExpiresAt   json.RawMessage      `json:"expires_at,omitempty"`
		Limits      *apiKeyLimitsRequest `json:"limits,omitempty"`
	}
	var wire wirePatch
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("patch must contain one JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(document, &fields); err != nil {
		return err
	}
	for _, name := range []string{"name", "priority", "scopes", "model_grants", "limits"} {
		if value, exists := fields[name]; exists && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("patch field cannot be null")
		}
	}
	request.Revision = wire.Revision
	request.Name = wire.Name
	request.Priority = wire.Priority
	request.Scopes = wire.Scopes
	request.ModelGrants = wire.ModelGrants
	request.Limits = wire.Limits
	if expiresDocument, exists := fields["expires_at"]; exists {
		request.ExpiresAtSet = true
		if !bytes.Equal(bytes.TrimSpace(expiresDocument), []byte("null")) {
			if err := json.Unmarshal(expiresDocument, &request.ExpiresAt); err != nil {
				return err
			}
		}
	}
	return nil
}

func (request patchAPIKeyRequest) hasMutation() bool {
	return request.Name != nil || request.Priority != nil || request.Scopes != nil ||
		request.ModelGrants != nil || request.ExpiresAtSet || request.Limits != nil
}

type rotateAPIKeyRequest struct {
	Revision       int64 `json:"revision"`
	OverlapSeconds int64 `json:"overlap_seconds"`
}

type apiKeyLimitsResponse struct {
	MaxConcurrency    any `json:"max_concurrency"`
	RequestsPerMinute any `json:"requests_per_minute"`
	TokensPerMinute   any `json:"tokens_per_minute"`
	DailyTokenLimit   any `json:"daily_token_limit"`
	MonthlyTokenLimit any `json:"monthly_token_limit"`
}

type apiKeyResourceResponse struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Prefix      string               `json:"prefix"`
	Priority    int                  `json:"priority"`
	Paused      bool                 `json:"paused"`
	Status      apikey.Status        `json:"status"`
	Scopes      []apikey.Scope       `json:"scopes"`
	ModelGrants []string             `json:"model_grants"`
	ExpiresAt   any                  `json:"expires_at"`
	Limits      apiKeyLimitsResponse `json:"limits"`
	Revision    int64                `json:"revision"`
	CreatedAt   int64                `json:"created_at"`
	UpdatedAt   int64                `json:"updated_at"`
}

func (handler *handler) registerAPIKeyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/settings/api-key-prefix", handler.apiKeyPrefix)
	mux.HandleFunc("PUT /api/admin/v1/settings/api-key-prefix", handler.apiKeyPrefix)
	handler.registerAPIKeyGroupRoutes(mux)
	mux.HandleFunc("GET /api/admin/v1/api-keys", handler.listAPIKeys)
	mux.HandleFunc("POST /api/admin/v1/api-keys", handler.createAPIKey)
	mux.HandleFunc("GET /api/admin/v1/api-keys/revoked", handler.listRevokedAPIKeys)
	mux.HandleFunc("GET /api/admin/v1/api-keys/{id}", handler.getAPIKey)
	mux.HandleFunc("PATCH /api/admin/v1/api-keys/{id}", handler.patchAPIKey)
	mux.HandleFunc("DELETE /api/admin/v1/api-keys/{id}", handler.deleteAPIKey)
	mux.HandleFunc("DELETE /api/admin/v1/api-keys/{id}/purge", handler.purgeAPIKey)
	mux.HandleFunc("POST /api/admin/v1/api-keys/{id}/pause", handler.pauseAPIKey)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys/{id}/pause", "POST", http.MethodPost)
	mux.HandleFunc("POST /api/admin/v1/api-keys/{id}/rotate", handler.rotateAPIKey)
	mux.HandleFunc("POST /api/admin/v1/api-keys/{id}/reveal", handler.revealAPIKey)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys", "GET, POST", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys/{id}", "GET, PATCH, DELETE", http.MethodGet, http.MethodPatch, http.MethodDelete)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys/{id}/rotate", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys/{id}/reveal", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys/{id}/purge", "DELETE", http.MethodDelete)
}

func (handler *handler) listAPIKeys(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	resources, err := handler.apiKeys.List(request.Context())
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	items := make([]apiKeyResourceResponse, len(resources))
	for index := range resources {
		items[index] = apiKeyResponse(resources[index])
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *handler) getAPIKey(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	resource, err := handler.apiKeys.Get(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, apiKeyResponse(resource))
}

func (handler *handler) createAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	var body createAPIKeyRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	issued, err := handler.apiKeys.Create(ctx, apiKeyCreateInput(body))
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	defer apikey.Clear(issued.Raw)
	handler.writeIssuedAPIKey(response, http.StatusCreated, issued)
}

func (handler *handler) patchAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	var body patchAPIKeyRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	if !body.hasMutation() {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	current, err := handler.apiKeys.Get(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	input := apikey.UpdateInput{
		Name: current.Name, Priority: current.Priority,
		Scopes:      append([]apikey.Scope(nil), current.Scopes...),
		ModelGrants: append([]string(nil), current.ModelGrants...),
		ExpiresAt:   current.ExpiresAt, Limits: current.Limits,
	}
	if body.Name != nil {
		input.Name = *body.Name
	}
	if body.Priority != nil {
		input.Priority = *body.Priority
	}
	if body.Scopes != nil {
		input.Scopes = append([]apikey.Scope(nil), (*body.Scopes)...)
	}
	if body.ModelGrants != nil {
		input.ModelGrants = append([]string(nil), (*body.ModelGrants)...)
	}
	if body.ExpiresAtSet {
		input.ExpiresAt = body.ExpiresAt
	}
	if body.Limits != nil {
		input.Limits = apiKeyLimitsInput(*body.Limits)
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	updated, err := handler.apiKeys.Update(ctx, current.ID, body.Revision, input)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, apiKeyResponse(updated))
}

func (handler *handler) deleteAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	var body revisionRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	if err := handler.apiKeys.Revoke(ctx, request.PathValue("id"), body.Revision); err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusNoContent)
}

func (handler *handler) purgeAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 || request.Body != nil && request.ContentLength != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	if err := handler.apiKeys.Purge(ctx, request.PathValue("id")); err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusNoContent)
}

type revokedAPIKeyResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Prefix    string `json:"prefix"`
	RevokedAt *int64 `json:"revoked_at"`
	Purgeable bool   `json:"purgeable"`
	BlockedBy string `json:"blocked_by"`
}

func (handler *handler) listRevokedAPIKeys(response http.ResponseWriter, request *http.Request) {
	_, err := handler.authorizeOwnerRead(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		writeError(response, http.StatusBadRequest, "validation_failed", "请求参数不符合已撤销 Key 清单契约")
		return
	}
	items, err := handler.apiKeys.ListRevoked(request.Context())
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *handler) rotateAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	var body rotateAPIKeyRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	issued, err := handler.apiKeys.Rotate(ctx, request.PathValue("id"), body.Revision, body.OverlapSeconds)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	defer apikey.Clear(issued.Raw)
	handler.writeIssuedAPIKey(response, http.StatusOK, issued)
}

func (handler *handler) revealAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	var body struct{}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	issued, err := handler.apiKeys.Reveal(ctx, request.PathValue("id"))
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	defer apikey.Clear(issued.Raw)
	handler.writeIssuedAPIKey(response, http.StatusOK, issued)
}

func (handler *handler) authorizeOwnerRead(request *http.Request) (auth.User, error) {
	user, _, err := handler.authenticateRequest(request)
	if err != nil {
		return auth.User{}, err
	}
	if user.Role != "owner" {
		return auth.User{}, errOwnerRequired
	}
	return user, nil
}

func (handler *handler) authorizeOwnerMutation(request *http.Request) (auth.User, error) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		return auth.User{}, err
	}
	if user.Role != "owner" {
		return auth.User{}, errOwnerRequired
	}
	return user, nil
}

func (handler *handler) writeAPIKeyAuthError(response http.ResponseWriter, err error) {
	if errors.Is(err, errOwnerRequired) {
		writeError(response, http.StatusForbidden, "owner_required", "该操作需要 Owner 权限")
		return
	}
	handler.writeAuthError(response, err)
}

func (handler *handler) writeAPIKeyError(response http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, apikey.ErrInvalidInput):
		writeError(response, http.StatusBadRequest, "validation_failed", "API Key 请求参数不符合安全策略")
	case errors.Is(err, apikey.ErrNotFound):
		writeError(response, http.StatusNotFound, "api_key_not_found", "API Key 不存在或已经撤销")
	case errors.Is(err, apikey.ErrConflict):
		writeError(response, http.StatusConflict, "resource_conflict", "API Key 名称已经存在或达到资源上限")
	case errors.Is(err, apikey.ErrRevisionConflict):
		writeError(response, http.StatusConflict, "revision_conflict", "API Key 已被其他操作修改")
	case errors.Is(err, apikey.ErrNoChanges):
		writeError(response, http.StatusConflict, "no_changes", "请求没有产生配置变化")
	case errors.Is(err, apikey.ErrRevealForbidden):
		writeError(response, http.StatusForbidden, "owner_required", "该操作需要 Owner 权限")
	case errors.Is(err, apikey.ErrNotRevoked):
		writeError(response, http.StatusConflict, "key_not_revoked", "仅已撤销的 Key 可以清除数据")
	case errors.Is(err, apikey.ErrKeyHasBilling):
		writeError(response, http.StatusConflict, "key_has_billing",
			"该 Key 存在账单历史，账本与发票为财务记录不可删除，已撤销 Key 默认隐藏")
	case errors.Is(err, apikey.ErrKeyHasRequests):
		writeError(response, http.StatusConflict, "key_has_request_history",
			"该 Key 存在按设计保留的请求明细，无法清除数据")
	default:
		writeError(response, http.StatusInternalServerError, "internal_error", "API Key 管理服务处理请求失败")
	}
}

func (handler *handler) writeIssuedAPIKey(response http.ResponseWriter, status int, issued apikey.Issued) {
	resourceDocument, err := json.Marshal(apiKeyResponse(issued.Resource))
	if err != nil {
		writeError(response, http.StatusInternalServerError, "internal_error", "API Key 响应编码失败")
		return
	}
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Pragma", "no-cache")
	response.Header().Set("Referrer-Policy", "no-referrer")
	response.WriteHeader(status)
	_, _ = response.Write([]byte(`{"resource":`))
	_, _ = response.Write(resourceDocument)
	_, _ = response.Write([]byte(`,"api_key":"`))
	_, _ = response.Write(issued.Raw)
	_, _ = response.Write([]byte(`"}` + "\n"))
}

func apiKeyResponse(resource apikey.Resource) apiKeyResourceResponse {
	return apiKeyResourceResponse{
		ID: resource.ID, Name: resource.Name, Prefix: resource.Prefix,
		Priority: resource.Priority, Status: resource.Status, Paused: resource.Paused,
		Scopes:      append([]apikey.Scope(nil), resource.Scopes...),
		ModelGrants: append([]string{}, resource.ModelGrants...),
		ExpiresAt:   managementInteger(resource.ExpiresAt),
		Limits: apiKeyLimitsResponse{
			MaxConcurrency:    managementInteger(resource.Limits.MaxConcurrency),
			RequestsPerMinute: managementInteger(resource.Limits.RequestsPerMinute),
			TokensPerMinute:   managementInteger(resource.Limits.TokensPerMinute),
			DailyTokenLimit:   managementInteger(resource.Limits.DailyTokenLimit),
			MonthlyTokenLimit: managementInteger(resource.Limits.MonthlyTokenLimit),
		},
		Revision: resource.Revision, CreatedAt: resource.CreatedAt, UpdatedAt: resource.UpdatedAt,
	}
}

func managementInteger(value *int64) any {
	if value == nil {
		return nil
	}
	if *value > apikey.MaximumManagementInteger {
		return strconv.FormatInt(*value, 10)
	}
	return *value
}

func apiKeyCreateInput(request createAPIKeyRequest) apikey.CreateInput {
	return apikey.CreateInput{
		Name: request.Name, Priority: request.Priority,
		Scopes: request.Scopes, ModelGrants: request.ModelGrants,
		ExpiresAt: request.ExpiresAt, Limits: apiKeyLimitsInput(request.Limits),
	}
}

func apiKeyLimitsInput(request apiKeyLimitsRequest) apikey.Limits {
	return apikey.Limits{
		MaxConcurrency:    request.MaxConcurrency,
		RequestsPerMinute: request.RequestsPerMinute,
		TokensPerMinute:   request.TokensPerMinute,
		DailyTokenLimit:   request.DailyTokenLimit,
		MonthlyTokenLimit: request.MonthlyTokenLimit,
	}
}

func apiKeyAuditContext(request *http.Request, user auth.User) (context.Context, error) {
	meta := requestMeta(request)
	return apikey.WithAuditMetadata(request.Context(), apikey.AuditMetadata{
		ActorAdminID: user.ID, RequestID: meta.RequestID, RemoteAddr: meta.RemoteAddr,
	})
}

func (handler *handler) pauseAPIKey(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	var body struct {
		Revision int64 `json:"revision"`
		Paused   *bool `json:"paused"`
	}
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	if body.Paused == nil || len(request.URL.Query()) != 0 {
		handler.writeAPIKeyError(response, apikey.ErrInvalidInput)
		return
	}
	ctx, err := apiKeyAuditContext(request, user)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	next, err := handler.apiKeys.SetPaused(ctx, request.PathValue("id"), body.Revision, *body.Paused)
	if err != nil {
		handler.writeAPIKeyError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, apiKeyResponse(next))
}

func (h *handler) apiKeyPrefix(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if _, err := h.authorizeOwnerRead(r); err != nil {
			h.writeAPIKeyAuthError(w, err)
			return
		}
		s, err := h.apiKeys.PrefixSettings(r.Context())
		if err != nil {
			h.writeAPIKeyError(w, err)
			return
		}
		writeJSON(w, 200, s)
		return
	}
	user, err := h.authorizeOwnerMutation(r)
	if err != nil {
		h.writeAPIKeyAuthError(w, err)
		return
	}
	ctx, err := apiKeyAuditContext(r, user)
	if err != nil {
		h.writeAPIKeyError(w, err)
		return
	}
	var input apikey.PrefixSettings
	if !h.decodeJSON(w, r, &input) {
		return
	}
	s, err := h.apiKeys.SavePrefixSettings(ctx, input)
	if err != nil {
		h.writeAPIKeyError(w, err)
		return
	}
	writeJSON(w, 200, s)
}
