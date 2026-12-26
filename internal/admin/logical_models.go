package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
)

type routeTargetRequest struct {
	Policy          catalog.TargetPolicy `json:"policy,omitempty"`
	PhysicalModelID string               `json:"physical_model_id"`
	Enabled         bool                 `json:"enabled"`
	Weight          int                  `json:"weight"`
	AutoConcurrency bool                 `json:"auto_concurrency"`
	MaxConcurrency  int                  `json:"max_concurrency"`
}

type createLogicalModelRequest struct {
	Rules       []catalog.RouteRule  `json:"rules,omitempty"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Enabled     bool                 `json:"enabled"`
	Targets     []routeTargetRequest `json:"targets"`
}

type patchLogicalModelRequest struct {
	Rules       *[]catalog.RouteRule `json:"rules,omitempty"`
	Revision    int64
	Name        *string
	Description *string
	Enabled     *bool
	Targets     *[]routeTargetRequest
}

func (request *patchLogicalModelRequest) UnmarshalJSON(document []byte) error {
	type wirePatch struct {
		Rules       *[]catalog.RouteRule  `json:"rules,omitempty"`
		Revision    int64                 `json:"revision"`
		Name        *string               `json:"name,omitempty"`
		Description *string               `json:"description,omitempty"`
		Enabled     *bool                 `json:"enabled,omitempty"`
		Targets     *[]routeTargetRequest `json:"targets,omitempty"`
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
	for _, name := range []string{"name", "description", "enabled", "targets", "rules"} {
		if value, exists := fields[name]; exists && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("patch field cannot be null")
		}
	}
	request.Revision = wire.Revision
	request.Rules = wire.Rules
	request.Name = wire.Name
	request.Description = wire.Description
	request.Enabled = wire.Enabled
	request.Targets = wire.Targets
	return nil
}

func (request patchLogicalModelRequest) hasMutation() bool {
	return request.Rules != nil || request.Name != nil || request.Description != nil || request.Enabled != nil || request.Targets != nil
}

type routeTargetResponse struct {
	Policy          catalog.TargetPolicy      `json:"policy,omitempty"`
	PhysicalModelID string                    `json:"physical_model_id"`
	BackendID       string                    `json:"backend_id"`
	BackendName     string                    `json:"backend_name"`
	UpstreamModelID string                    `json:"upstream_model_id"`
	Availability    catalog.ModelAvailability `json:"availability"`
	Enabled         bool                      `json:"enabled"`
	Weight          int                       `json:"weight"`
	AutoConcurrency bool                      `json:"auto_concurrency"`
	MaxConcurrency  int                       `json:"max_concurrency"`
	CreatedAt       int64                     `json:"created_at"`
	UpdatedAt       int64                     `json:"updated_at"`
}

type logicalModelResponse struct {
	Rules       []catalog.RouteRule   `json:"rules,omitempty"`
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Enabled     bool                  `json:"enabled"`
	Revision    int64                 `json:"revision"`
	Targets     []routeTargetResponse `json:"targets"`
	CreatedAt   int64                 `json:"created_at"`
	UpdatedAt   int64                 `json:"updated_at"`
}

func (handler *handler) registerLogicalModelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/logical-models", handler.listLogicalModels)
	mux.HandleFunc("POST /api/admin/v1/logical-models", handler.createLogicalModel)
	mux.HandleFunc("GET /api/admin/v1/logical-models/{id}", handler.getLogicalModel)
	mux.HandleFunc("PATCH /api/admin/v1/logical-models/{id}", handler.patchLogicalModel)
	mux.HandleFunc("DELETE /api/admin/v1/logical-models/{id}", handler.deleteLogicalModel)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/logical-models", "GET, POST", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/logical-models/{id}", "GET, PATCH, DELETE", http.MethodGet, http.MethodPatch, http.MethodDelete)
}

func (handler *handler) listLogicalModels(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeLogicalModelError(response, catalog.ErrInvalidInput)
		return
	}
	models, err := handler.catalog.ListLogicalModels(request.Context())
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	items := make([]logicalModelResponse, len(models))
	for index := range models {
		items[index] = logicalModelResource(models[index])
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *handler) getLogicalModel(response http.ResponseWriter, request *http.Request) {
	if _, _, err := handler.authenticateRequest(request); err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeLogicalModelError(response, catalog.ErrInvalidInput)
		return
	}
	model, err := handler.catalog.GetLogicalModel(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, logicalModelResource(model))
}

func (handler *handler) createLogicalModel(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeLogicalModelError(response, catalog.ErrInvalidInput)
		return
	}
	var body createLogicalModelRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	model, err := handler.catalog.CreateLogicalModel(ctx, catalog.CreateLogicalModelInput{
		Name: body.Name, Description: body.Description,
		Rules: body.Rules, Enabled: body.Enabled, Targets: logicalModelTargetInputs(body.Targets),
	})
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	writeJSON(response, http.StatusCreated, logicalModelResource(model))
}

func (handler *handler) patchLogicalModel(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeLogicalModelError(response, catalog.ErrInvalidInput)
		return
	}
	var body patchLogicalModelRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	if !body.hasMutation() {
		handler.writeLogicalModelError(response, catalog.ErrInvalidInput)
		return
	}
	current, err := handler.catalog.GetLogicalModel(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	input := catalog.UpdateLogicalModelInput{
		Name: current.Name, Description: current.Description,
		Rules: current.Rules, Enabled: current.Enabled, Targets: make([]catalog.RouteTargetInput, len(current.Targets)),
	}
	for index, target := range current.Targets {
		input.Targets[index] = catalog.RouteTargetInput{
			PhysicalModelID: target.PhysicalModelID, Enabled: target.Enabled,
			Policy: target.Policy, Weight: target.Weight, MaxConcurrency: target.MaxConcurrency, AutoConcurrency: target.AutoConcurrency,
		}
	}
	if body.Name != nil {
		input.Name = *body.Name
	}
	if body.Description != nil {
		input.Description = *body.Description
	}
	if body.Enabled != nil {
		input.Enabled = *body.Enabled
	}
	if body.Rules != nil {
		input.Rules = *body.Rules
	}
	if body.Targets != nil {
		input.Targets = logicalModelTargetInputs(*body.Targets)
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	updated, err := handler.catalog.UpdateLogicalModel(ctx, current.ID, body.Revision, input)
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	writeJSON(response, http.StatusOK, logicalModelResource(updated))
}

func (handler *handler) deleteLogicalModel(response http.ResponseWriter, request *http.Request) {
	user, _, err := handler.authorizeMutation(request)
	if err != nil {
		handler.writeAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writeLogicalModelError(response, catalog.ErrInvalidInput)
		return
	}
	var body revisionRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	ctx, err := catalogAuditContext(request, user)
	if err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	if err := handler.catalog.ArchiveLogicalModel(ctx, request.PathValue("id"), body.Revision); err != nil {
		handler.writeLogicalModelError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusNoContent)
}

func logicalModelTargetInputs(targets []routeTargetRequest) []catalog.RouteTargetInput {
	result := make([]catalog.RouteTargetInput, len(targets))
	for index, target := range targets {
		result[index] = catalog.RouteTargetInput{
			PhysicalModelID: target.PhysicalModelID, Enabled: target.Enabled,
			Policy: target.Policy, Weight: target.Weight, MaxConcurrency: target.MaxConcurrency, AutoConcurrency: target.AutoConcurrency,
		}
	}
	return result
}

func logicalModelResource(model catalog.LogicalModel) logicalModelResponse {
	targets := make([]routeTargetResponse, len(model.Targets))
	for index, target := range model.Targets {
		targets[index] = routeTargetResponse{
			PhysicalModelID: target.PhysicalModelID, BackendID: target.BackendID,
			BackendName: target.BackendName, UpstreamModelID: target.UpstreamModelID,
			Availability: target.Availability, Enabled: target.Enabled,
			Policy: target.Policy, Weight: target.Weight, MaxConcurrency: target.MaxConcurrency, AutoConcurrency: target.AutoConcurrency,
			CreatedAt: target.CreatedAt, UpdatedAt: target.UpdatedAt,
		}
	}
	rules := make([]catalog.RouteRule, len(model.Rules))
	copy(rules, model.Rules)
	for i := range rules {
		if rules[i].TargetIDs == nil {
			rules[i].TargetIDs = []string{}
		}
	}
	return logicalModelResponse{
		ID: model.ID, Name: model.Name, Description: model.Description,
		Enabled: model.Enabled, Revision: model.Revision, Targets: targets, Rules: rules,
		CreatedAt: model.CreatedAt, UpdatedAt: model.UpdatedAt,
	}
}

func (handler *handler) writeLogicalModelError(response http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, catalog.ErrInvalidInput):
		writeError(response, http.StatusBadRequest, "validation_failed", "LogicalModel 请求参数不符合安全策略")
	case errors.Is(err, catalog.ErrLogicalModelNotFound):
		writeError(response, http.StatusNotFound, "logical_model_not_found", "LogicalModel 不存在或已经归档")
	case errors.Is(err, catalog.ErrLogicalModelConflict):
		writeError(response, http.StatusConflict, "resource_conflict", "LogicalModel 名称已经存在或达到资源上限")
	case errors.Is(err, catalog.ErrRevisionConflict):
		writeError(response, http.StatusConflict, "revision_conflict", "LogicalModel 已被其他操作修改")
	case errors.Is(err, catalog.ErrNoChanges):
		writeError(response, http.StatusConflict, "no_changes", "请求没有产生配置变化")
	default:
		writeError(response, http.StatusInternalServerError, "internal_error", "LogicalModel 管理服务处理请求失败")
	}
}
