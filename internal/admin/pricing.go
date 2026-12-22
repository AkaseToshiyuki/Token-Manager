package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
)

type pricingVersionRequest struct {
	AllowEstimated         bool                `json:"allow_estimated"`
	DefaultInputRate       int64               `json:"default_input_rate"`
	DefaultOutputRate      int64               `json:"default_output_rate"`
	DefaultCachedInputRate *int64              `json:"default_cached_input_rate"`
	ModelRates             []billing.ModelRate `json:"model_rates"`
}

type createPricingPlanRequest struct {
	Name     string `json:"name"`
	Currency string `json:"currency"`
	pricingVersionRequest
}

func (request *createPricingPlanRequest) UnmarshalJSON(document []byte) error {
	type wire struct {
		Name                   string              `json:"name"`
		Currency               string              `json:"currency"`
		AllowEstimated         bool                `json:"allow_estimated"`
		DefaultInputRate       int64               `json:"default_input_rate"`
		DefaultOutputRate      int64               `json:"default_output_rate"`
		DefaultCachedInputRate *int64              `json:"default_cached_input_rate"`
		ModelRates             []billing.ModelRate `json:"model_rates"`
	}
	var value wire
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	request.Name, request.Currency = value.Name, value.Currency
	request.pricingVersionRequest = pricingVersionRequest{
		AllowEstimated: value.AllowEstimated, DefaultInputRate: value.DefaultInputRate,
		DefaultOutputRate: value.DefaultOutputRate, DefaultCachedInputRate: value.DefaultCachedInputRate,
		ModelRates: value.ModelRates,
	}
	return nil
}

type createPricingVersionRequest struct {
	Revision int64 `json:"revision"`
	pricingVersionRequest
}

func (request *createPricingVersionRequest) UnmarshalJSON(document []byte) error {
	type wire struct {
		Revision               int64               `json:"revision"`
		AllowEstimated         bool                `json:"allow_estimated"`
		DefaultInputRate       int64               `json:"default_input_rate"`
		DefaultOutputRate      int64               `json:"default_output_rate"`
		DefaultCachedInputRate *int64              `json:"default_cached_input_rate"`
		ModelRates             []billing.ModelRate `json:"model_rates"`
	}
	var value wire
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	request.Revision = value.Revision
	request.pricingVersionRequest = pricingVersionRequest{
		AllowEstimated: value.AllowEstimated, DefaultInputRate: value.DefaultInputRate,
		DefaultOutputRate: value.DefaultOutputRate, DefaultCachedInputRate: value.DefaultCachedInputRate,
		ModelRates: value.ModelRates,
	}
	return nil
}

type setPricingAssignmentRequest struct {
	ExpectedAssignment json.RawMessage `json:"expected_assignment_id"`
	PricingVersion     json.RawMessage `json:"pricing_version_id"`
}

// patchPricingPlanRequest 只允许修改名称与状态；币种出现在请求体一律
// 拒绝（currency_immutable），由触发器兜底数据库层不可变。
type patchPricingPlanRequest struct {
	revision         int64
	name             *string
	status           *string
	currencyProvided bool
}

func (request *patchPricingPlanRequest) UnmarshalJSON(document []byte) error {
	type wire struct {
		Name     *string `json:"name,omitempty"`
		Status   *string `json:"status,omitempty"`
		Revision int64   `json:"revision"`
	}
	var value wire
	decoder := json.NewDecoder(bytes.NewReader(document))
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("patch must contain one JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(document, &fields); err != nil {
		return err
	}
	for name := range fields {
		switch name {
		case "name", "status", "revision":
		case "currency":
			request.currencyProvided = true
		default:
			return fmt.Errorf("unknown field %q", name)
		}
	}
	for _, name := range []string{"name", "status"} {
		if raw, exists := fields[name]; exists && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return errors.New("patch field cannot be null")
		}
	}
	request.name, request.status, request.revision = value.Name, value.Status, value.Revision
	return nil
}

func (handler *handler) registerPricingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/v1/pricing-plans", handler.listPricingPlans)
	mux.HandleFunc("POST /api/admin/v1/pricing-plans", handler.createPricingPlan)
	mux.HandleFunc("GET /api/admin/v1/pricing-plans/{id}", handler.getPricingPlan)
	mux.HandleFunc("PATCH /api/admin/v1/pricing-plans/{id}", handler.patchPricingPlan)
	mux.HandleFunc("DELETE /api/admin/v1/pricing-plans/{id}", handler.deletePricingPlan)
	mux.HandleFunc("POST /api/admin/v1/pricing-plans/{id}/versions", handler.createPricingVersion)
	mux.HandleFunc("GET /api/admin/v1/pricing-assignments", handler.listPricingAssignments)
	mux.HandleFunc("GET /api/admin/v1/billing-insights", handler.billingInsights)
	mux.HandleFunc("GET /api/admin/v1/billing-subjects", handler.listBillingSubjects)
	mux.HandleFunc("POST /api/admin/v1/api-keys/{id}/pricing", handler.setPricingAssignment)
	mux.HandleFunc("GET /api/admin/v1/money-budgets/{key}/{currency}", handler.moneyBudget)
	mux.HandleFunc("PUT /api/admin/v1/money-budgets/{key}/{currency}", handler.moneyBudget)
	mux.HandleFunc("POST /api/admin/v1/invoice-preview", handler.previewInvoice)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/invoice-preview", "POST", http.MethodPost)
	mux.HandleFunc("GET /api/admin/v1/invoices", handler.listInvoices)
	mux.HandleFunc("POST /api/admin/v1/invoices", handler.generateInvoice)
	mux.HandleFunc("POST /api/admin/v1/invoices/{id}/adjustments", handler.adjustInvoice)
	mux.HandleFunc("GET /api/admin/v1/invoices/{id}", handler.getInvoice)
	mux.HandleFunc("GET /api/admin/v1/invoices/{id}/csv", handler.exportInvoiceCSV)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/pricing-plans", "GET, POST", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/pricing-plans/{id}", "GET, PATCH, DELETE", http.MethodGet, http.MethodPatch, http.MethodDelete)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/pricing-plans/{id}/versions", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/pricing-assignments", "GET", http.MethodGet)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/billing-insights", "GET", http.MethodGet)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/billing-subjects", "GET", http.MethodGet)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/api-keys/{id}/pricing", "POST", http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/invoices", "GET, POST", http.MethodGet, http.MethodPost)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/invoices/{id}", "GET", http.MethodGet)
	registerBackendMethodFallbacks(mux, "/api/admin/v1/invoices/{id}/csv", "GET", http.MethodGet)
}

func (handler *handler) listBillingSubjects(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	items, err := handler.billing.ListSubjects(request.Context())
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *handler) listPricingPlans(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	plans, err := handler.billing.ListPlans(request.Context())
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": plans})
}

func (handler *handler) getPricingPlan(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	plan, err := handler.billing.GetPlan(request.Context(), request.PathValue("id"))
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, plan)
}

func (handler *handler) createPricingPlan(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	var body createPricingPlanRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	plan, err := handler.billing.CreatePlan(billingAuditContext(request, user), billing.CreatePlanInput{
		Name: body.Name, Currency: body.Currency, Version: billingVersionInput(body.pricingVersionRequest),
	})
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusCreated, plan)
}

func (handler *handler) patchPricingPlan(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	var body patchPricingPlanRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	if body.currencyProvided {
		handler.writePricingError(response, billing.ErrImmutableField)
		return
	}
	if body.name == nil && body.status == nil {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	input := billing.PlanPatchInput{Revision: body.revision}
	if body.name != nil {
		input.Name = body.name
	}
	if body.status != nil {
		status := billing.Status(*body.status)
		input.Status = &status
	}
	plan, err := handler.billing.UpdatePlan(billingAuditContext(request, user), request.PathValue("id"), input)
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, plan)
}

func (handler *handler) deletePricingPlan(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	if err := handler.billing.DeletePlan(billingAuditContext(request, user), request.PathValue("id")); err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(http.StatusNoContent)
}

func (handler *handler) createPricingVersion(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	var body createPricingVersionRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	plan, err := handler.billing.CreateVersion(
		billingAuditContext(request, user), request.PathValue("id"), body.Revision,
		billingVersionInput(body.pricingVersionRequest),
	)
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusCreated, plan)
}

func (handler *handler) listPricingAssignments(response http.ResponseWriter, request *http.Request) {
	if _, err := handler.authorizeOwnerRead(request); err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	assignments, err := handler.billing.ListAssignments(request.Context())
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": assignments})
}

func (handler *handler) setPricingAssignment(response http.ResponseWriter, request *http.Request) {
	user, err := handler.authorizeOwnerMutation(request)
	if err != nil {
		handler.writeAPIKeyAuthError(response, err)
		return
	}
	if len(request.URL.Query()) != 0 {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	var body setPricingAssignmentRequest
	if !handler.decodeJSON(response, request, &body) {
		return
	}
	expected, ok := nullablePricingID(body.ExpectedAssignment)
	if !ok {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	version, ok := nullablePricingID(body.PricingVersion)
	if !ok {
		handler.writePricingError(response, billing.ErrInvalidInput)
		return
	}
	assignment, err := handler.billing.SetAssignment(
		billingAuditContext(request, user), request.PathValue("id"), expected, version,
	)
	if err != nil {
		handler.writePricingError(response, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	writeJSON(response, http.StatusOK, map[string]any{"assignment": assignment})
}

func nullablePricingID(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", true
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return "", false
	}
	return value, true
}

func billingVersionInput(request pricingVersionRequest) billing.VersionInput {
	return billing.VersionInput{
		AllowEstimated: request.AllowEstimated, DefaultInputRate: request.DefaultInputRate,
		DefaultOutputRate: request.DefaultOutputRate, DefaultCachedInputRate: request.DefaultCachedInputRate,
		ModelRates: append([]billing.ModelRate(nil), request.ModelRates...),
	}
}

func billingAuditContext(request *http.Request, user auth.User) context.Context {
	meta := requestMeta(request)
	return billing.WithAuditMetadata(request.Context(), billing.AuditMetadata{
		ActorAdminID: user.ID, RequestID: meta.RequestID, RemoteAddr: meta.RemoteAddr,
	})
}

func (handler *handler) writePricingError(response http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, billing.ErrInvalidInput):
		writeError(response, http.StatusBadRequest, "validation_failed", "计费请求参数无效")
	case errors.Is(err, billing.ErrNotFound):
		writeError(response, http.StatusNotFound, "pricing_not_found", "价格方案、版本、账单或 API Key 不存在")
	case errors.Is(err, billing.ErrSettlementPending):
		writeError(response, http.StatusConflict, "invoice_settlement_pending", "该账期仍有请求等待结算，请在请求结束后重新生成账单")
	case errors.Is(err, billing.ErrConflict):
		writeError(response, http.StatusConflict, "resource_conflict", "价格方案名称冲突或达到资源上限")
	case errors.Is(err, billing.ErrRevisionConflict):
		writeError(response, http.StatusConflict, "revision_conflict", "计费配置已被其他管理员修改")
	case errors.Is(err, billing.ErrNoChanges):
		writeError(response, http.StatusConflict, "no_changes", "请求没有产生计费配置变化")
	case errors.Is(err, billing.ErrForbidden):
		writeError(response, http.StatusForbidden, "owner_required", "该操作需要 Owner 权限")
	case errors.Is(err, billing.ErrPlanInUse):
		writeError(response, http.StatusConflict, "plan_in_use", "该方案存在历史版本与账单引用，请改用归档")
	case errors.Is(err, billing.ErrImmutableField):
		writeError(response, http.StatusBadRequest, "currency_immutable", "币种不可变更：价格方案币种创建后永久固定，调整价格请创建新版本")
	case errors.Is(err, billing.ErrVersionSuperseded):
		writeError(response, http.StatusConflict, "version_superseded", "该版本已由自动迁移取代：创建新版本时活跃指派会自动前移，旧版本不再接受新指派")
	default:
		writeError(response, http.StatusInternalServerError, "internal_error", "计费管理服务处理请求失败")
	}
}

func (h *handler) moneyBudget(w http.ResponseWriter, r *http.Request) {
	key, currency := r.PathValue("key"), r.PathValue("currency")
	var b billing.MoneyBudget
	var err error
	if r.Method == http.MethodGet {
		if _, e := h.authorizeOwnerRead(r); e != nil {
			h.writeAPIKeyAuthError(w, e)
			return
		}
		b, err = h.billing.MoneyBudget(r.Context(), key, currency)
	} else {
		user, e := h.authorizeOwnerMutation(r)
		if e != nil {
			h.writeAPIKeyAuthError(w, e)
			return
		}
		var input struct {
			Revision int64           `json:"revision"`
			Limit    json.RawMessage `json:"limit_micros"`
		}
		if !h.decodeJSON(w, r, &input) {
			return
		}
		if len(input.Limit) == 0 || json.Unmarshal(input.Limit, &b.Limit) != nil {
			h.writePricingError(w, billing.ErrInvalidInput)
			return
		}
		b.APIKeyID = key
		b.Currency = currency
		b.Revision = input.Revision
		b, err = h.billing.SaveMoneyBudget(billingAuditContext(r, user), b)
	}
	if err != nil {
		h.writePricingError(w, err)
		return
	}
	writeJSON(w, 200, b)
}

func (handler *handler) billingInsights(w http.ResponseWriter, r *http.Request) {
	if _, err := handler.authorizeOwnerRead(r); err != nil {
		handler.writeAPIKeyAuthError(w, err)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q) != 1 || len(q["api_key_id"]) != 1 {
		handler.writePricingError(w, billing.ErrInvalidInput)
		return
	}
	report, err := handler.billing.Insights(r.Context(), q.Get("api_key_id"))
	if err != nil {
		handler.writePricingError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, report)
}
