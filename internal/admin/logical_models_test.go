package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type logicalModelHTTPFixture struct {
	handler http.Handler
	store   *store.Store
	session *http.Cookie
	csrf    *http.Cookie
	ownerID string
}

func TestLogicalModelManagementAPICRUDIsSafeRevisionedAndAudited(t *testing.T) {
	fixture := newLogicalModelHTTPFixture(t)
	defer fixture.store.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	unauthenticated := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/logical-models", "", nil)
	assertErrorCode(t, unauthenticated, http.StatusUnauthorized, "unauthorized")
	missingCSRF := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/logical-models", `{
        "name":"chat/default","description":"default pool","enabled":true,
        "targets":[{"physical_model_id":"physical-a","enabled":true,"weight":100,"max_concurrency":2}]
    }`, map[string]string{"Content-Type": "application/json"}, fixture.session, fixture.csrf)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")

	createdResponse := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/logical-models", `{
        "name":"chat/default","description":"default pool","enabled":true,
        "targets":[{"physical_model_id":"physical-a","enabled":true,"weight":0,"max_concurrency":0}]
    }`, headers, fixture.session, fixture.csrf)
	if createdResponse.Code != http.StatusCreated || strings.Contains(createdResponse.Body.String(), "http://10.0.0.8:8000") {
		t.Fatalf("create LogicalModel = %d", createdResponse.Code)
	}
	var created logicalModelResponse
	if err := json.Unmarshal(createdResponse.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Name != "chat/default" || created.Revision != 1 ||
		len(created.Targets) != 1 || created.Targets[0].BackendName != "Internal vLLM" ||
		created.Targets[0].UpstreamModelID != "upstream/model-a" ||
		!created.Targets[0].AutoConcurrency || created.Targets[0].Weight != 100 || created.Targets[0].MaxConcurrency != 1 {
		t.Fatalf("created LogicalModel = %+v", created)
	}

	listed := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/logical-models", "", nil, fixture.session)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), `"name":"chat/default"`) ||
		strings.Contains(listed.Body.String(), "http://10.0.0.8:8000") {
		t.Fatalf("list LogicalModels = %d", listed.Code)
	}
	got := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/logical-models/"+created.ID, "", nil, fixture.session)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"backend_name":"Internal vLLM"`) {
		t.Fatalf("get LogicalModel = %d %s", got.Code, got.Body.String())
	}

	nullPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/logical-models/"+created.ID,
		`{"revision":1,"name":null}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, nullPatch, http.StatusBadRequest, "invalid_json")
	patchedResponse := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/logical-models/"+created.ID, `{
        "revision":1,"name":"chat/primary","description":"renamed pool",
        "targets":[{"physical_model_id":"physical-b","enabled":true,"weight":200,"max_concurrency":4}]
    }`, headers, fixture.session, fixture.csrf)
	if patchedResponse.Code != http.StatusOK {
		t.Fatalf("patch LogicalModel = %d %s", patchedResponse.Code, patchedResponse.Body.String())
	}
	var patched logicalModelResponse
	if err := json.Unmarshal(patchedResponse.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.Name != "chat/primary" || patched.Revision != 2 || len(patched.Targets) != 1 ||
		patched.Targets[0].PhysicalModelID != "physical-b" || patched.Targets[0].Weight != 200 {
		t.Fatalf("patched LogicalModel = %+v", patched)
	}
	stale := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/logical-models/"+created.ID,
		`{"revision":1,"description":"stale"}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, stale, http.StatusConflict, "revision_conflict")
	wrongMethod := serve(t, fixture.handler, http.MethodPut, "/api/admin/v1/logical-models/"+created.ID,
		`{}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")

	deleted := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/logical-models/"+created.ID,
		`{"revision":2}`, headers, fixture.session, fixture.csrf)
	if deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
		t.Fatalf("archive LogicalModel = %d %q", deleted.Code, deleted.Body.String())
	}
	missing := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/logical-models/"+created.ID, "", nil, fixture.session)
	assertErrorCode(t, missing, http.StatusNotFound, "logical_model_not_found")
	var auditCount int
	if err := fixture.store.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE actor_admin_id = ? AND resource_id = ?
  AND event_type IN ('logical_model.create', 'logical_model.update', 'logical_model.archive')`,
		fixture.ownerID, created.ID).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 3 {
		t.Fatalf("LogicalModel audit count = %d, want 3", auditCount)
	}
}

func TestLogicalModelAPIRejectsUnknownTargetsQueriesAndJSON(t *testing.T) {
	fixture := newLogicalModelHTTPFixture(t)
	defer fixture.store.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	unknownJSON := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/logical-models", `{
        "name":"bad","description":"","enabled":false,
        "targets":[{"physical_model_id":"physical-a","enabled":false,"weight":1,"max_concurrency":1}],
        "extra":true
    }`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, unknownJSON, http.StatusBadRequest, "invalid_json")
	unknownTarget := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/logical-models", `{
        "name":"bad","description":"","enabled":false,
        "targets":[{"physical_model_id":"missing","enabled":false,"weight":1,"max_concurrency":1}]
    }`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, unknownTarget, http.StatusBadRequest, "validation_failed")
	badQuery := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/logical-models?include_url=true", "", nil, fixture.session)
	assertErrorCode(t, badQuery, http.StatusBadRequest, "validation_failed")
}

func newLogicalModelHTTPFixture(t *testing.T) logicalModelHTTPFixture {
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
	if _, err := database.DB().Exec(`
INSERT INTO backends (
    id, name, base_url, configured_provider, enabled, revision, created_at, updated_at
) VALUES ('backend-a', 'Internal vLLM', 'http://10.0.0.8:8000', 'auto', 0, 1, 1, 1)`); err != nil {
		database.Close()
		t.Fatal(err)
	}
	for index, modelID := range []string{"physical-a", "physical-b"} {
		if _, err := database.DB().Exec(`
INSERT INTO physical_models (
    id, backend_id, upstream_model_id, owned_by, availability,
    first_seen_at, last_seen_at, metadata_json
) VALUES (?, 'backend-a', ?, '', 'available', 1, 1, '{}')`,
			modelID, "upstream/model-"+string(rune('a'+index))); err != nil {
			database.Close()
			t.Fatal(err)
		}
	}
	repository, err := catalog.NewRepository(database.DB(), bytes.Repeat([]byte{0x4d}, 32))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	keys, err := apikey.NewRepository(database.DB(), bytes.Repeat([]byte{0x4d}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return logicalModelHTTPFixture{
		handler: NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, Catalog: repository, APIKeys: keys}),
		store:   database, ownerID: setup.User.ID,
		session: &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token},
		csrf:    &http.Cookie{Name: CSRFCookieName, Value: setup.Session.CSRFToken},
	}
}

func TestExplainUsesSavedRuleKeyScopeAndEffectiveCapacity(t *testing.T) {
	f := newLogicalModelHTTPFixture(t)
	defer f.store.Close()
	db := f.store.DB()
	ctx := context.Background()
	master := bytes.Repeat([]byte{0x4d}, 32)
	repo, err := catalog.NewRepository(db, master)
	if err != nil {
		t.Fatal(err)
	}
	b, err := repo.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{Name: "explain", BaseURL: "http://localhost:8957", ConfiguredProvider: catalog.ProviderVLLM, Credential: catalog.NoCredential(), Probe: catalog.VerifiedProbeSnapshot{ObservedAt: time.Now().UTC().Add(-time.Millisecond), EffectiveProvider: catalog.ProviderVLLM, ProviderConfidence: catalog.ConfidenceMedium, HealthState: catalog.HealthHealthy, ReasonCode: catalog.ReasonProbeOK, Models: catalog.ModelDiscoveryResult{Complete: true, Models: []catalog.DiscoveredModel{{UpstreamModelID: "served", MetadataJSON: "{}"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	items, err := repo.ListModels(ctx, b.ID)
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	m, err := repo.CreateLogicalModel(ctx, catalog.CreateLogicalModelInput{Name: "explain", Enabled: true, Targets: []catalog.RouteTargetInput{{PhysicalModelID: items[0].ID, Enabled: true, MaxConcurrency: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	keyRepo, err := apikey.NewRepository(db, master)
	if err != nil {
		t.Fatal(err)
	}
	issued, err := keyRepo.Create(ctx, apikey.CreateInput{Name: "trial", Scopes: []apikey.Scope{apikey.ScopeOpenAI}, ModelGrants: []string{m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	defer apikey.Clear(issued.Raw)
	headers := map[string]string{"Content-Type": "application/json", CSRFHeaderName: f.csrf.Value, "Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin"}
	base := "/api/admin/v1/logical-models/" + m.ID
	body, _ := json.Marshal(map[string]any{"revision": m.Revision, "rules": []catalog.RouteRule{{Endpoint: "responses", TargetIDs: []string{items[0].ID}}}})
	patch := serve(t, f.handler, http.MethodPatch, base, string(body), headers, f.session, f.csrf)
	if patch.Code != 200 {
		t.Fatalf("patch %d %s", patch.Code, patch.Body.String())
	}
	try := func(protocol, endpoint string) string {
		q, _ := json.Marshal(catalog.RouteRequest{KeyID: issued.Resource.ID, Protocol: protocol, Endpoint: endpoint, EstimatedTokens: 5})
		r := serve(t, f.handler, http.MethodPost, base+"/explain", string(q), headers, f.session, f.csrf)
		if r.Code != 200 {
			t.Fatalf("explain %d %s", r.Code, r.Body.String())
		}
		return r.Body.String()
	}
	if got := try("openai", "responses"); !strings.Contains(got, `"rule":1`) || !strings.Contains(got, `"max_concurrency":7`) {
		t.Fatal(got)
	}
	if got := try("claude", "messages"); !strings.Contains(got, "key_ineligible") {
		t.Fatal(got)
	}
}

func TestLogicalModelRuleTargetIDsAlwaysArrays(t *testing.T) {
	model := catalog.LogicalModel{Rules: []catalog.RouteRule{
		{TargetTags: []string{"long"}}, {RequiredCapabilities: []string{"vision"}}, {TargetIDs: []string{"t"}},
	}}
	raw, err := json.Marshal(logicalModelResource(model))
	if err != nil || bytes.Count(raw, []byte(`"target_ids":[]`)) != 2 || !bytes.Contains(raw, []byte(`"target_ids":["t"]`)) || model.Rules[0].TargetIDs != nil {
		t.Fatalf("invalid rule projection %s: %v", raw, err)
	}
}
