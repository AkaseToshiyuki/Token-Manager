package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/billing"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestPricingManagementAPIPlanVersionAndAssignmentLifecycle(t *testing.T) {
	fixture := newPricingHTTPFixture(t)
	defer fixture.database.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	unauthorized := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/pricing-plans", "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	missingCSRF := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/pricing-plans", `{
        "name":"Internal CNY","currency":"CNY","allow_estimated":false,
        "default_input_rate":100000,"default_output_rate":200000,"model_rates":[]
    }`, map[string]string{"Content-Type": "application/json"}, fixture.session, fixture.csrf)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")

	createdResponse := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/pricing-plans", `{
        "name":"Internal CNY","currency":"CNY","allow_estimated":false,
        "default_input_rate":100000,"default_output_rate":200000,
        "default_cached_input_rate":80000,
        "model_rates":[{"logical_model_id":"logical-1","input_rate":300000,"output_rate":400000,"cached_input_rate":30000}]
    }`, headers, fixture.session, fixture.csrf)
	if createdResponse.Code != http.StatusCreated || createdResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("create pricing plan=%d headers=%v body=%s", createdResponse.Code, createdResponse.Header(), createdResponse.Body.String())
	}
	var plan billing.Plan
	if err := json.Unmarshal(createdResponse.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Revision != 1 || len(plan.Versions) != 1 || len(plan.Versions[0].ModelRates) != 1 ||
		plan.Versions[0].DefaultCachedInputRate == nil || *plan.Versions[0].DefaultCachedInputRate != 80000 ||
		plan.Versions[0].ModelRates[0].CachedInputRate == nil || *plan.Versions[0].ModelRates[0].CachedInputRate != 30000 {
		t.Fatalf("created plan=%+v", plan)
	}

	versionResponse := serve(t, fixture.handler, http.MethodPost,
		"/api/admin/v1/pricing-plans/"+plan.ID+"/versions", `{
            "revision":1,"allow_estimated":true,
            "default_input_rate":500000,"default_output_rate":600000,"model_rates":[]
        }`, headers, fixture.session, fixture.csrf)
	if versionResponse.Code != http.StatusCreated {
		t.Fatalf("create pricing version=%d body=%s", versionResponse.Code, versionResponse.Body.String())
	}
	if err := json.Unmarshal(versionResponse.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Revision != 2 || len(plan.Versions) != 2 || plan.Versions[0].Version != 2 {
		t.Fatalf("versioned plan=%+v", plan)
	}

	assignmentResponse := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys/key-1/pricing", `{
        "expected_assignment_id":null,"pricing_version_id":"`+plan.Versions[0].ID+`"
    }`, headers, fixture.session, fixture.csrf)
	if assignmentResponse.Code != http.StatusOK {
		t.Fatalf("set assignment=%d body=%s", assignmentResponse.Code, assignmentResponse.Body.String())
	}
	var assignmentEnvelope struct {
		Assignment *billing.Assignment `json:"assignment"`
	}
	if err := json.Unmarshal(assignmentResponse.Body.Bytes(), &assignmentEnvelope); err != nil || assignmentEnvelope.Assignment == nil {
		t.Fatalf("assignment envelope=%+v err=%v", assignmentEnvelope, err)
	}
	assignment := assignmentEnvelope.Assignment
	if assignment.APIKeyName != "Agent Team" || assignment.APIKeyPrefix == "" || assignment.PricingVersionID != plan.Versions[0].ID ||
		strings.Contains(assignmentResponse.Body.String(), "AbCdEfGhIjKlMnOp") {
		t.Fatalf("unsafe assignment=%+v body=%s", assignment, assignmentResponse.Body.String())
	}

	stale := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys/key-1/pricing", `{
        "expected_assignment_id":null,"pricing_version_id":null
    }`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, stale, http.StatusConflict, "revision_conflict")
	removed := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys/key-1/pricing", `{
        "expected_assignment_id":"`+assignment.ID+`","pricing_version_id":null
    }`, headers, fixture.session, fixture.csrf)
	if removed.Code != http.StatusOK || !strings.Contains(removed.Body.String(), `"assignment":null`) {
		t.Fatalf("remove assignment=%d body=%s", removed.Code, removed.Body.String())
	}

	listed := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/pricing-plans", "", nil, fixture.session)
	if listed.Code != http.StatusOK || listed.Header().Get("Cache-Control") != "no-store" || !strings.Contains(listed.Body.String(), "Internal CNY") {
		t.Fatalf("list plans=%d headers=%v body=%s", listed.Code, listed.Header(), listed.Body.String())
	}
	assignments := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/pricing-assignments", "", nil, fixture.session)
	if assignments.Code != http.StatusOK || !strings.Contains(assignments.Body.String(), `"items":[]`) {
		t.Fatalf("list assignments=%d body=%s", assignments.Code, assignments.Body.String())
	}
	var auditCount int
	if err := fixture.database.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE event_type IN ('pricing_plan.create', 'pricing_plan.version', 'pricing_assignment.set')`).Scan(&auditCount); err != nil || auditCount != 4 {
		t.Fatalf("billing audit count=%d err=%v", auditCount, err)
	}
}

type pricingHTTPFixture struct {
	handler  http.Handler
	database *store.Store
	session  *http.Cookie
	csrf     *http.Cookie
}

func newPricingHTTPFixture(t *testing.T) pricingHTTPFixture {
	t.Helper()
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "tokenmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(directory, "setup-token")
	authService, err := auth.New(context.Background(), database.DB(), auth.Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: 2 * time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 3, Lockout: time.Minute,
	})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	setup, err := authService.SetupOwner(context.Background(), auth.SetupInput{
		Token: strings.TrimSpace(string(token)), Username: "owner", DisplayName: "Owner",
		Password: "correct horse battery staple",
	}, auth.RequestMeta{})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	statements := []string{
		`INSERT INTO logical_models(id, name, enabled, revision, created_at, updated_at)
         VALUES ('logical-1', 'logical/chat', 1, 1, 1, 1)`,
		`INSERT INTO api_keys(id, name, public_id, priority, status, revision, created_at, updated_at)
         VALUES ('key-1', 'Agent Team', 'AbCdEfGhIjKlMnOp', 3, 'active', 1, 1, 1)`,
	}
	for _, statement := range statements {
		if _, err := database.DB().Exec(statement); err != nil {
			database.Close()
			t.Fatal(err)
		}
	}
	repository, err := billing.NewRepository(database.DB())
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	return pricingHTTPFixture{
		handler:  NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, Billing: repository}),
		database: database,
		session:  &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token},
		csrf:     &http.Cookie{Name: CSRFCookieName, Value: setup.Session.CSRFToken},
	}
}

func TestPricingPlanPatchAndDeleteLifecycle(t *testing.T) {
	fixture := newPricingHTTPFixture(t)
	defer fixture.database.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	created := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/pricing-plans", `{
        "name":"Alpha","currency":"CNY","allow_estimated":false,
        "default_input_rate":100000,"default_output_rate":200000,"model_rates":[]
    }`, headers, fixture.session, fixture.csrf)
	if created.Code != http.StatusCreated {
		t.Fatalf("create plan=%d body=%s", created.Code, created.Body.String())
	}
	var plan billing.Plan
	if err := json.Unmarshal(created.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}

	// 未鉴权的 PATCH/DELETE 被拒绝。
	unauthorizedPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID, `{"revision":1}`, nil)
	assertErrorCode(t, unauthorizedPatch, http.StatusUnauthorized, "unauthorized")
	unauthorizedDelete := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/pricing-plans/"+plan.ID, "", nil)
	assertErrorCode(t, unauthorizedDelete, http.StatusUnauthorized, "unauthorized")
	// 缺少 CSRF 的写操作被拒绝。
	missingCSRF := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID, `{"revision":1}`,
		map[string]string{"Content-Type": "application/json"}, fixture.session)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")
	// 币种出现在 body 一律拒绝（明确错误，触发器兜底）。
	currencyPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"currency":"USD","revision":1}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, currencyPatch, http.StatusBadRequest, "currency_immutable")
	// 未知字段拒绝。
	unknownPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"default_input_rate":1,"revision":1}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, unknownPatch, http.StatusBadRequest, "invalid_json")
	// 空补丁拒绝。
	emptyPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"revision":1}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, emptyPatch, http.StatusBadRequest, "validation_failed")

	// 改名成功并返回更新后的 plan JSON。
	renamed := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"name":"Alpha-2","revision":1}`, headers, fixture.session, fixture.csrf)
	if renamed.Code != http.StatusOK || renamed.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("rename plan=%d body=%s", renamed.Code, renamed.Body.String())
	}
	var patched billing.Plan
	if err := json.Unmarshal(renamed.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.Name != "Alpha-2" || patched.Revision != 2 {
		t.Fatalf("patched plan=%+v", patched)
	}
	// revision CAS 冲突。
	stalePatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"name":"Alpha-3","revision":1}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, stalePatch, http.StatusConflict, "revision_conflict")

	// 归档：status 置 archived，返回归档字段。
	archived := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"status":"archived","revision":2}`, headers, fixture.session, fixture.csrf)
	if archived.Code != http.StatusOK {
		t.Fatalf("archive plan=%d body=%s", archived.Code, archived.Body.String())
	}
	if err := json.Unmarshal(archived.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.Status != billing.StatusArchived || patched.ArchivedAt == nil {
		t.Fatalf("archived plan=%+v", patched)
	}
	// 详情保留归档方案可见。
	detail := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/pricing-plans/"+plan.ID, "", nil, fixture.session)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `"status":"archived"`) {
		t.Fatalf("archived detail=%d body=%s", detail.Code, detail.Body.String())
	}
	// 恢复。
	restore := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"status":"active","revision":3}`, headers, fixture.session, fixture.csrf)
	if restore.Code != http.StatusOK || !strings.Contains(restore.Body.String(), `"archived_at":null`) {
		t.Fatalf("restore plan=%d body=%s", restore.Code, restore.Body.String())
	}

	// 方案版本被价格指派引用（计费历史）时不能物理删除，应改用归档。
	assigned := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys/key-1/pricing", `{
        "expected_assignment_id":null,"pricing_version_id":"`+patched.Versions[0].ID+`"
    }`, headers, fixture.session, fixture.csrf)
	if assigned.Code != http.StatusOK {
		t.Fatalf("assign version=%d body=%s", assigned.Code, assigned.Body.String())
	}
	referencedDelete := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/pricing-plans/"+plan.ID, "", headers, fixture.session, fixture.csrf)
	assertErrorCode(t, referencedDelete, http.StatusConflict, "plan_in_use")
	// 不存在的方案 404。
	missingDelete := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/pricing-plans/pricing-plan-missing", "", headers, fixture.session, fixture.csrf)
	assertErrorCode(t, missingDelete, http.StatusNotFound, "pricing_not_found")
	// 不支持的方法返回 405 与 Allow 头。
	methodNotAllowed := serve(t, fixture.handler, http.MethodPut, "/api/admin/v1/pricing-plans/"+plan.ID, `{}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, methodNotAllowed, http.StatusMethodNotAllowed, "method_not_allowed")

	var auditCount int
	if err := fixture.database.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE event_type IN ('pricing_plan.update', 'pricing_plan.delete')`).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatalf("plan management audit count=%d err=%v", auditCount, err)
	}
}

func TestPricingPlanDeleteWithoutBillingHistory(t *testing.T) {
	fixture := newPricingHTTPFixture(t)
	defer fixture.database.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	created := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/pricing-plans", `{
        "name":"Unused","currency":"USD","allow_estimated":false,
        "default_input_rate":100000,"default_output_rate":200000,"model_rates":[]
    }`, headers, fixture.session, fixture.csrf)
	if created.Code != http.StatusCreated {
		t.Fatalf("create plan=%d body=%s", created.Code, created.Body.String())
	}
	var plan billing.Plan
	if err := json.Unmarshal(created.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	// 归档后仍可删除（无计费历史引用）。
	archived := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/pricing-plans/"+plan.ID,
		`{"status":"archived","revision":1}`, headers, fixture.session, fixture.csrf)
	if archived.Code != http.StatusOK {
		t.Fatalf("archive plan=%d body=%s", archived.Code, archived.Body.String())
	}
	deleted := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/pricing-plans/"+plan.ID, "", headers, fixture.session, fixture.csrf)
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete plan=%d body=%s", deleted.Code, deleted.Body.String())
	}
	detail := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/pricing-plans/"+plan.ID, "", nil, fixture.session)
	assertErrorCode(t, detail, http.StatusNotFound, "pricing_not_found")
}

func TestBillingInsightsAccess(t *testing.T) {
	f := newPricingHTTPFixture(t)
	defer f.database.Close()
	const url = "/api/admin/v1/billing-insights?api_key_id="
	assertErrorCode(t, serve(t, f.handler, "GET", url+"key-1", "", nil), 401, "unauthorized")
	for q, status := range map[string]int{"key-1": 200, "other": 404, "": 400, "key-1&api_key_id=key-2": 400} {
		resp := serve(t, f.handler, "GET", url+q, "", nil, f.session)
		if resp.Code != status {
			t.Fatalf("%s: %d", q, resp.Code)
		}
		if status == 200 && (resp.Header().Get("Cache-Control") != "no-store" || !strings.Contains(resp.Body.String(), `"hours":[]`)) {
			t.Fatal("invalid empty response")
		}
	}
}
