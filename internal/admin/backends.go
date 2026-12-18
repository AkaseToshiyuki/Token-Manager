package admin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type credentialRequest struct {
	Type   catalog.CredentialType `json:"type"`
	Secret string                 `json:"secret,omitempty"`
}

type createBackendRequest struct {
	Name       string             `json:"name"`
	BaseURL    string             `json:"base_url"`
	Provider   catalog.Provider   `json:"provider"`
	Enabled    bool               `json:"enabled"`
	Credential *credentialRequest `json:"credential,omitempty"`
}

type testBackendRequest struct {
	Name       string             `json:"name,omitempty"`
	BaseURL    string             `json:"base_url"`
	Provider   catalog.Provider   `json:"provider"`
	Credential *credentialRequest `json:"credential,omitempty"`
}

type patchBackendRequest struct {
	Revision   int64              `json:"revision"`
	Name       *string            `json:"name,omitempty"`
	BaseURL    *string            `json:"base_url,omitempty"`
	Provider   *catalog.Provider  `json:"provider,omitempty"`
	Enabled    *bool              `json:"enabled,omitempty"`
	Credential *credentialRequest `json:"credential,omitempty"`
}

func (request *patchBackendRequest) UnmarshalJSON(document []byte) error {
	type plainPatch patchBackendRequest
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*plainPatch)(request)); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("patch must contain one JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(document, &fields); err != nil {
		return err
	}
	for _, name := range []string{"name", "base_url", "provider", "enabled", "credential"} {
		if value, exists := fields[name]; exists && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("patch fields cannot be null")
		}
	}
	return nil
}

type revisionRequest struct {
	Revision int64 `json:"revision"`
}

type backendHealthResponse struct {
	State                catalog.HealthState      `json:"state"`
	Circuit              catalog.CircuitState     `json:"circuit"`
	ConsecutiveFailures  int                      `json:"consecutive_failures"`
	ConsecutiveSuccesses int                      `json:"consecutive_successes"`
	LastProbeAt          *int64                   `json:"last_probe_at"`
	LastSuccessAt        *int64                   `json:"last_success_at"`
	LastLatencyMillis    *int64                   `json:"last_latency_ms"`
	LastReasonCode       catalog.HealthReasonCode `json:"last_reason_code"`
	CircuitOpenUntil     *int64                   `json:"circuit_open_until"`
}

type modelSummaryResponse struct {
	Available   int `json:"available"`
	Unavailable int `json:"unavailable"`
}

type backendResponse struct {
	ID                 string                     `json:"id"`
	Name               string                     `json:"name"`
	BaseURL            string                     `json:"base_url"`
	ConfiguredProvider catalog.Provider           `json:"configured_provider"`
	EffectiveProvider  catalog.Provider           `json:"effective_provider"`
	ProviderConfidence catalog.ProviderConfidence `json:"provider_confidence"`
	Credential         catalog.CredentialView     `json:"credential"`
	Enabled            bool                       `json:"enabled"`
	Revision           int64                      `json:"revision"`
	Health             backendHealthResponse      `json:"health"`
	ModelSummary       modelSummaryResponse       `json:"model_summary"`
	CreatedAt          int64                      `json:"created_at"`
	UpdatedAt          int64                      `json:"updated_at"`
}

type evidenceResponse struct {
	Provider   catalog.Provider               `json:"provider"`
	Source     catalog.ProviderEvidenceSource `json:"source"`
	Code       catalog.ProviderEvidenceCode   `json:"code"`
	Confidence catalog.ProviderConfidence     `json:"confidence"`
	Summary    string                         `json:"summary"`
}

type testBackendResponse struct {
	EffectiveProvider  catalog.Provider           `json:"effective_provider"`
	ProviderConfidence catalog.ProviderConfidence `json:"provider_confidence"`
	HealthState        catalog.HealthState        `json:"health_state"`
	ReasonCode         catalog.HealthReasonCode   `json:"reason_code"`
	LatencyMillis      int64                      `json:"latency_ms"`
	ModelCount         int                        `json:"model_count"`
	Evidence           []evidenceResponse         `json:"evidence"`
}

type modelResponse struct {
	DetectedConcurrency int                       `json:"detected_concurrency"`
	ID                  string                    `json:"id"`
	UpstreamModelID     string                    `json:"upstream_model_id"`
	OwnedBy             string                    `json:"owned_by"`
	Availability        catalog.ModelAvailability `json:"availability"`
	FirstSeenAt         int64                     `json:"first_seen_at"`
	LastSeenAt          int64                     `json:"last_seen_at"`
	UnavailableSince    *int64                    `json:"unavailable_since"`
	Metadata            json.RawMessage           `json:"metadata"`
}

type healthEventResponse struct {
	ID                   int64                    `json:"id"`
	PreviousHealthState  catalog.HealthState      `json:"previous_health_state"`
	HealthState          catalog.HealthState      `json:"health_state"`
	PreviousCircuitState catalog.CircuitState     `json:"previous_circuit_state"`
	CircuitState         catalog.CircuitState     `json:"circuit_state"`
	ReasonCode           catalog.HealthReasonCode `json:"reason_code"`
	ObservedAt           int64                    `json:"observed_at"`
	BackendRevision      int64                    `json:"backend_revision"`
}

func (handler *handler) registerBackendRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/backends", handler.listBackends)
	mux.HandleFunc("POST /api/admin/v1/backends/test", handler.testBackend)
	mux.HandleFunc("POST /api/admin/v1/backends", handler.createBackend)
	mux.HandleFunc("GET /api/admin/v1/backends/{id}", handler.getBackend)
	mux.HandleFunc("PATCH /api/admin/v1/backends/{id}", handler.patchBackend)
	mux.HandleFunc("DELETE /api/admin/v1/backends/{id}", handler.deleteBackend)
	mux.HandleFunc("POST /api/admin/v1/backends/{id}/probe", handler.probeBackend)
	mux.HandleFunc("GET /api/admin/v1/backends/{id}/models", handler.listBackendModels)
	mux.HandleFunc("GET /api/admin/v1/backends/{id}/health-events", handler.listBackendHealthEvents)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/backends", "GET, POST", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/backends/test", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/backends/{id}", "GET, PATCH, DELETE", http.MethodGet, http.MethodPatch, http.MethodDelete)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/backends/{id}/probe", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/backends/{id}/models", "GET", http.MethodGet)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/backends/{id}/health-events", "GET", http.MethodGet)
}

func registerBackendMethodFallbacks(mux *http.ServeMux, path, allow string, supported ...string) {
	allowed := make(map[string]struct{}, len(supported))
	for _, method := range supported {
		allowed[method] = struct{}{}
	}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if _, ok := allowed[method]; ok {
			continue
		}
		mux.HandleFunc(method+" "+path, func(response http.ResponseWriter, _ *http.Request) {
			response.Header().Set("Allow", allow)
			writeError(response, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不受支持")
		})
	}
}

func (handler *handler) listBackends(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeBackendError(response, catalog.ErrInvalidInput)
		return
	}
	backends, err := handler.backends.ListBackends(request.Context())
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	items := make([]backendResponse, 0, len(backends))
	for _, backend := range backends {
		item, err := handler.backendResource(request.Context(), backend)
		if err != nil {
			handler.writeBackendError(response, err)
			return
		}
		items = append(items, item)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *handler) getBackend(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeBackendError(response, catalog.ErrInvalidInput)
		return
	}
	backend, err := handler.backends.GetBackend(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	resource, err := handler.backendResource(request.Context(), backend)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, resource)
}

func (handler *handler) testBackend(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authorizeMutation(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	var body testBackendRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	baseURL, valid := handler.normalizeBackendURL(response, body.BaseURL)
	if !valid {
		return
	}
	body.BaseURL = baseURL
	credential, clearSecret, err := createCredential(body.Credential)
	defer clearSecret()
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	result, err := handler.backends.TestConnection(request.Context(), backendservice.ConnectionInput{
		BaseURL: body.BaseURL, ConfiguredProvider: body.Provider,
		Credential: credential, CollectManualEvidence: true,
	})
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	evidence := make([]evidenceResponse, len(result.Snapshot.ProviderEvidence))
	for index, item := range result.Snapshot.ProviderEvidence {
		evidence[index] = evidenceResponse{
			Provider: item.Provider, Source: item.Source, Code: item.Code,
			Confidence: item.Confidence, Summary: item.Summary,
		}
	}
	writeJSON(response, http.StatusOK, testBackendResponse{
		EffectiveProvider:  result.Snapshot.EffectiveProvider,
		ProviderConfidence: result.Snapshot.ProviderConfidence,
		HealthState:        result.Snapshot.HealthState, ReasonCode: result.Snapshot.ReasonCode,
		LatencyMillis: result.Snapshot.LatencyMillis,
		ModelCount:    len(result.Snapshot.Models.Models), Evidence: evidence,
	})
}

func (handler *handler) createBackend(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	var body createBackendRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	baseURL, valid := handler.normalizeBackendURL(response, body.BaseURL)
	if !valid {
		return
	}
	body.BaseURL = baseURL
	credential, clearSecret, err := createCredential(body.Credential)
	defer clearSecret()
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	backend, err := handler.backends.CreateBackend(ctx, backendservice.CreateBackendInput{
		Name: body.Name, BaseURL: body.BaseURL, ConfiguredProvider: body.Provider,
		Enabled: body.Enabled, Credential: credential,
	})
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	resource, err := handler.backendResource(ctx, backend)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	writeJSON(response, http.StatusCreated, resource)
}

func (handler *handler) patchBackend(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	var body patchBackendRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	if body.Revision < 1 || (body.Name == nil && body.BaseURL == nil && body.Provider == nil && body.Enabled == nil && body.Credential == nil) {
		handler.writeBackendError(response, catalog.ErrInvalidInput)
		return
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	current, err := handler.backends.GetBackend(ctx, request.PathValue("id"))
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	name, baseURL, provider, enabled := current.Name, current.BaseURL, current.ConfiguredProvider, current.Enabled
	if body.Name != nil {
		name = *body.Name
	}
	if body.BaseURL != nil {
		var valid bool
		baseURL, valid = handler.normalizeBackendURL(response, *body.BaseURL)
		if !valid {
			return
		}
	}
	if body.Provider != nil {
		provider = *body.Provider
	}
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	credential, clearSecret, err := updateCredential(body.Credential)
	defer clearSecret()
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	updated, err := handler.backends.UpdateBackend(ctx, current.ID, body.Revision, backendservice.UpdateBackendInput{
		Name: name, BaseURL: baseURL, ConfiguredProvider: provider,
		Enabled: enabled, Credential: credential,
	})
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	resource, err := handler.backendResource(ctx, updated)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, resource)
}

func (handler *handler) normalizeBackendURL(response http.ResponseWriter, raw string) (string, bool) {
	canonical, err := upstreamhttp.NormalizeServerBaseURL(raw)
	if err != nil {
		writeError(response, http.StatusBadRequest, "invalid_backend_url", "请填写 HTTP(S) 服务根地址或 /v1 地址")
		return "", false
	}
	return canonical, true
}

func (handler *handler) deleteBackend(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	var body revisionRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	if err := handler.backends.ArchiveBackend(ctx, request.PathValue("id"), body.Revision); err != nil {
		handler.writeBackendError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusNoContent)
}

func (handler *handler) probeBackend(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	var body revisionRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	if _, err := handler.backends.ProbeBackend(ctx, request.PathValue("id"), body.Revision); err != nil {
		handler.writeBackendError(response, err)
		return
	}
	backend, err := handler.backends.GetBackend(ctx, request.PathValue("id"))
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	resource, err := handler.backendResource(ctx, backend)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, resource)
}

func (handler *handler) listBackendModels(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if !validQueryKeys(request, "limit", "cursor") {
		handler.writeBackendError(response, catalog.ErrInvalidInput)
		return
	}
	limit, err := parseListLimit(request, 100, 200)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	var cursor *catalog.ModelCursor
	if values, exists := request.URL.Query()["cursor"]; exists {
		if len(values) != 1 {
			handler.writeBackendError(response, catalog.ErrInvalidInput)
			return
		}
		cursor, err = decodeModelCursor(values[0])
		if err != nil {
			handler.writeBackendError(response, err)
			return
		}
	}
	page, err := handler.backends.ListModelsPage(request.Context(), request.PathValue("id"), limit, cursor)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	items := make([]modelResponse, len(page.Items))
	for index, model := range page.Items {
		items[index] = modelResponse{
			ID: model.ID, UpstreamModelID: model.UpstreamModelID, OwnedBy: model.OwnedBy,
			Availability: model.Availability, FirstSeenAt: model.FirstSeenAt, LastSeenAt: model.LastSeenAt,
			DetectedConcurrency: model.DetectedConcurrency, UnavailableSince: model.UnavailableSince, Metadata: json.RawMessage(model.MetadataJSON),
		}
	}
	var nextCursor *string
	if page.NextCursor != nil {
		encoded, err := encodeModelCursor(*page.NextCursor)
		if err != nil {
			handler.writeBackendError(response, err)
			return
		}
		nextCursor = &encoded
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "next_cursor": nextCursor})
}

func (handler *handler) listBackendHealthEvents(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if !validQueryKeys(request, "limit", "before_id") {
		handler.writeBackendError(response, catalog.ErrInvalidInput)
		return
	}
	limit, err := parseListLimit(request, 100, 200)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	var beforeID int64
	if values, exists := request.URL.Query()["before_id"]; exists {
		if len(values) != 1 {
			handler.writeBackendError(response, catalog.ErrInvalidInput)
			return
		}
		beforeID, err = strconv.ParseInt(values[0], 10, 64)
		if err != nil || beforeID < 1 {
			handler.writeBackendError(response, catalog.ErrInvalidInput)
			return
		}
	}
	page, err := handler.backends.ListHealthEvents(request.Context(), request.PathValue("id"), limit, beforeID)
	if err != nil {
		handler.writeBackendError(response, err)
		return
	}
	items := make([]healthEventResponse, len(page.Items))
	for index, event := range page.Items {
		items[index] = healthEventResponse{
			ID: event.ID, PreviousHealthState: event.PreviousHealthState, HealthState: event.HealthState,
			PreviousCircuitState: event.PreviousCircuitState, CircuitState: event.CircuitState,
			ReasonCode: event.ReasonCode, ObservedAt: event.ObservedAt, BackendRevision: event.BackendRevision,
		}
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "next_before_id": page.NextBeforeID})
}

func (handler *handler) backendResource(ctx context.Context, backend catalog.Backend) (backendResponse, error) {
	health, err := handler.backends.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		return backendResponse{}, err
	}
	summary, err := handler.backends.GetModelSummary(ctx, backend.ID)
	if err != nil {
		return backendResponse{}, err
	}
	return backendResponse{
		ID: backend.ID, Name: backend.Name, BaseURL: backend.BaseURL,
		ConfiguredProvider: backend.ConfiguredProvider, EffectiveProvider: backend.EffectiveProvider,
		ProviderConfidence: backend.ProviderConfidence, Credential: backend.Credential,
		Enabled: backend.Enabled, Revision: backend.Revision,
		Health: backendHealthResponse{
			State: health.Health, Circuit: health.Circuit,
			ConsecutiveFailures: health.ConsecutiveFailures, ConsecutiveSuccesses: health.ConsecutiveSuccesses,
			LastProbeAt: health.LastProbeAt, LastSuccessAt: health.LastSuccessAt,
			LastLatencyMillis: health.LastLatencyMillis, LastReasonCode: health.LastReasonCode,
			CircuitOpenUntil: health.CircuitOpenUntil,
		},
		ModelSummary: modelSummaryResponse{Available: summary.Available, Unavailable: summary.Unavailable},
		CreatedAt:    backend.CreatedAt, UpdatedAt: backend.UpdatedAt,
	}, nil
}

func createCredential(input *credentialRequest) (catalog.CredentialInput, func(), error) {
	if input == nil || input.Type == "" || input.Type == catalog.CredentialNone {
		if input != nil && input.Secret != "" {
			return catalog.CredentialInput{}, func() {}, catalog.ErrInvalidInput
		}
		return catalog.NoCredential(), func() {}, nil
	}
	if input.Type != catalog.CredentialBearer || input.Secret == "" {
		return catalog.CredentialInput{}, func() {}, catalog.ErrInvalidInput
	}
	secret := []byte(input.Secret)
	return catalog.BearerCredential(secret), func() { clear(secret) }, nil
}

func updateCredential(input *credentialRequest) (catalog.CredentialUpdate, func(), error) {
	if input == nil {
		return catalog.PreserveCredential(), func() {}, nil
	}
	if input.Type == catalog.CredentialNone && input.Secret == "" {
		return catalog.RemoveCredential(), func() {}, nil
	}
	if input.Type != catalog.CredentialBearer || input.Secret == "" {
		return catalog.CredentialUpdate{}, func() {}, catalog.ErrInvalidInput
	}
	secret := []byte(input.Secret)
	return catalog.ReplaceCredential(secret), func() { clear(secret) }, nil
}

func catalogAuditContext(request *http.Request, user auth.User) (context.Context, error) {
	meta := requestMeta(request)
	return catalog.WithAuditMetadata(request.Context(), catalog.AuditMetadata{
		ActorAdminID: user.ID, RequestID: meta.RequestID, RemoteAddr: meta.RemoteAddr,
	})
}

func parseListLimit(request *http.Request, defaultValue, maximum int) (int, error) {
	values := request.URL.Query()["limit"]
	if len(values) == 0 {
		return defaultValue, nil
	}
	if len(values) != 1 {
		return 0, catalog.ErrInvalidInput
	}
	value, err := strconv.Atoi(values[0])
	if err != nil || value < 1 || value > maximum {
		return 0, catalog.ErrInvalidInput
	}
	return value, nil
}

func validQueryKeys(request *http.Request, allowed ...string) bool {
	known := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		known[name] = struct{}{}
	}
	for name, values := range request.URL.Query() {
		if _, ok := known[name]; !ok || len(values) != 1 {
			return false
		}
	}
	return true
}

type modelCursorPayload struct {
	UpstreamModelID string `json:"u"`
	ID              string `json:"i"`
}

func encodeModelCursor(cursor catalog.ModelCursor) (string, error) {
	document, err := json.Marshal(modelCursorPayload{UpstreamModelID: cursor.UpstreamModelID, ID: cursor.ID})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(document), nil
}

func decodeModelCursor(value string) (*catalog.ModelCursor, error) {
	if value == "" || len(value) > 2048 {
		return nil, catalog.ErrInvalidInput
	}
	document, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(document) > 1024 {
		return nil, catalog.ErrInvalidInput
	}
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	var payload modelCursorPayload
	if err := decoder.Decode(&payload); err != nil {
		return nil, catalog.ErrInvalidInput
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) || payload.UpstreamModelID == "" || payload.ID == "" {
		return nil, catalog.ErrInvalidInput
	}
	return &catalog.ModelCursor{UpstreamModelID: payload.UpstreamModelID, ID: payload.ID}, nil
}

func (handler *handler) writeBackendError(response http.ResponseWriter, err error) {
	if code, ok := backendservice.CodeOf(err); ok {
		switch code {
		case backendservice.CodeInvalidBackendURL:
			writeError(response, http.StatusBadRequest, string(code), "后端地址格式无效或不是 canonical URL")
		case backendservice.CodeValidationFailed:
			writeError(response, http.StatusBadRequest, string(code), "后端请求参数不符合安全策略")
		case backendservice.CodeDestinationNotAllowed, backendservice.CodeProviderDetectionInconclusive:
			writeError(response, http.StatusUnprocessableEntity, string(code), "后端地址或 provider 无法通过安全验证")
		case backendservice.CodeProbeBusy:
			response.Header().Set("Retry-After", "1")
			writeError(response, http.StatusTooManyRequests, string(code), "后端探测容量已满，请稍后重试")
		case backendservice.CodeUpstreamTimeout, backendservice.CodeProbeCanceled:
			writeError(response, http.StatusGatewayTimeout, "upstream_timeout", "后端探测超时")
		case backendservice.CodeUpstreamUnreachable, backendservice.CodeUpstreamTLSError,
			backendservice.CodeUpstreamRedirectForbidden, backendservice.CodeUpstreamInvalidResponse:
			writeError(response, http.StatusBadGateway, string(code), "后端探测失败")
		default:
			writeError(response, http.StatusInternalServerError, "internal_error", "后端管理服务处理请求失败")
		}
		return
	}
	switch {
	case errors.Is(err, catalog.ErrCredentialDestinationChanged):
		writeError(response, http.StatusBadRequest, "validation_failed", "后端地址已改变，请为新地址重新输入 Bearer Token，或选择无鉴权以清除旧凭据。")
	case errors.Is(err, catalog.ErrInvalidInput), errors.Is(err, catalog.ErrIncompleteModelSnapshot),
		errors.Is(err, catalog.ErrVerifiedProbeRequired), errors.Is(err, catalog.ErrBackendNotEnabled),
		errors.Is(err, catalog.ErrProbeNotPermitted), errors.Is(err, catalog.ErrProbeLeaseExpired):
		writeError(response, http.StatusBadRequest, "validation_failed", "请求参数或 Backend 状态不允许该操作")
	case errors.Is(err, catalog.ErrBackendNotFound):
		writeError(response, http.StatusNotFound, "backend_not_found", "Backend 不存在或已经归档")
	case errors.Is(err, catalog.ErrBackendConflict):
		writeError(response, http.StatusConflict, "backend_conflict", "Backend 名称或地址已经存在")
	case errors.Is(err, catalog.ErrRevisionConflict):
		writeError(response, http.StatusConflict, "revision_conflict", "Backend 已被其他操作修改")
	case errors.Is(err, catalog.ErrStaleProbeResult):
		writeError(response, http.StatusConflict, "stale_probe_result", "探测期间 Backend 配置已经改变")
	case errors.Is(err, catalog.ErrNoChanges):
		writeError(response, http.StatusConflict, "no_changes", "请求没有产生配置变化")
	default:
		writeError(response, http.StatusInternalServerError, "internal_error", "后端管理服务处理请求失败")
	}
}
