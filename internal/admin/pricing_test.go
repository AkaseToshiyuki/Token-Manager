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
