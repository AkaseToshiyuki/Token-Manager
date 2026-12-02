package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type backendHTTPFixture struct {
	handler http.Handler
	store   *store.Store
	session *http.Cookie
	csrf    *http.Cookie
}

func TestBackendManagementAPIEndToEndSecurityAndPagination(t *testing.T) {
	const bearer = "api-backend-secret"
	var requests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.Header.Get("Authorization") != "Bearer "+bearer {
			response.WriteHeader(http.StatusUnauthorized)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/version":
			_, _ = response.Write([]byte(`{"version":"0.27.1"}`))
		case "/health":
			response.WriteHeader(http.StatusNoContent)
		case "/v1/models":
			_, _ = response.Write([]byte(`{"data":[{"id":"model-a"},{"id":"model-b","owned_by":"team"}]}`))
		default:
			http.NotFound(response, request)
		}
	}))
	t.Cleanup(upstream.Close)
	fixture := newBackendHTTPFixture(t)
	defer fixture.store.Close()

	unauthenticated := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/backends", "", nil)
	assertErrorCode(t, unauthenticated, http.StatusUnauthorized, "unauthorized")
	missingCSRF := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/backends/test", `{
        "base_url":`+quoteJSON(upstream.URL)+`,"provider":"auto","credential":{"type":"none"}
    }`, map[string]string{"Content-Type": "application/json"}, fixture.session, fixture.csrf)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")

	mutationHeaders := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	tested := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/backends/test", `{
        "name":"ignored-test-name","base_url":`+quoteJSON(upstream.URL+"/v1/")+`,"provider":"auto",
        "credential":{"type":"bearer","secret":"`+bearer+`"}
    }`, mutationHeaders, fixture.session, fixture.csrf)
	if tested.Code != http.StatusOK || strings.Contains(tested.Body.String(), bearer) ||
		!strings.Contains(tested.Body.String(), `"effective_provider":"vllm"`) ||
		!strings.Contains(tested.Body.String(), `"model_count":2`) {
		t.Fatalf("test response = %d %s", tested.Code, tested.Body.String())
	}
	listedAfterTest := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/backends", "", nil, fixture.session)
	if listedAfterTest.Code != http.StatusOK || !strings.Contains(listedAfterTest.Body.String(), `"items":[]`) {
		t.Fatalf("test persisted Backend: %d %s", listedAfterTest.Code, listedAfterTest.Body.String())
	}
	if requests.Load() != 5 {
		t.Fatalf("test requests = %d, want 5", requests.Load())
	}

	created := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/backends", `{
        "name":"api-vllm","base_url":`+quoteJSON(upstream.URL+"/v1")+`,"provider":"auto","enabled":true,
        "credential":{"type":"bearer","secret":"`+bearer+`"}
    }`, mutationHeaders, fixture.session, fixture.csrf)
	if created.Code != http.StatusCreated || strings.Contains(created.Body.String(), bearer) {
		t.Fatalf("create response = %d %s", created.Code, created.Body.String())
	}
	if !strings.Contains(created.Body.String(), `"credential":{"type":"bearer","configured":true}`) {
		t.Fatalf("credential view does not use the frozen JSON shape: %s", created.Body.String())
	}
	var backend backendResponse
	if err := json.Unmarshal(created.Body.Bytes(), &backend); err != nil {
		t.Fatal(err)
	}
	if backend.ID == "" || !backend.Enabled || backend.Revision != 1 ||
		backend.EffectiveProvider != catalog.ProviderVLLM || backend.ModelSummary.Available != 2 ||
		!backend.Credential.Configured {
		t.Fatalf("created Backend = %+v", backend)
	}

	got := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/backends/"+backend.ID, "", nil, fixture.session)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"name":"api-vllm"`) {
		t.Fatalf("get Backend = %d %s", got.Code, got.Body.String())
	}
	models := serve(t, fixture.handler, http.MethodGet,
		"/api/admin/v1/backends/"+backend.ID+"/models?limit=1", "", nil, fixture.session)
	if models.Code != http.StatusOK {
		t.Fatalf("models = %d %s", models.Code, models.Body.String())
	}
	var modelPage struct {
		Items      []modelResponse `json:"items"`
		NextCursor *string         `json:"next_cursor"`
	}
	if err := json.Unmarshal(models.Body.Bytes(), &modelPage); err != nil {
		t.Fatal(err)
	}
	if len(modelPage.Items) != 1 || modelPage.Items[0].UpstreamModelID != "model-a" || modelPage.NextCursor == nil {
		t.Fatalf("first model API page = %+v", modelPage)
	}
	nextModels := serve(t, fixture.handler, http.MethodGet,
		"/api/admin/v1/backends/"+backend.ID+"/models?limit=1&cursor="+*modelPage.NextCursor,
		"", nil, fixture.session)
	if nextModels.Code != http.StatusOK || !strings.Contains(nextModels.Body.String(), `"upstream_model_id":"model-b"`) {
		t.Fatalf("next models = %d %s", nextModels.Code, nextModels.Body.String())
	}
	badQuery := serve(t, fixture.handler, http.MethodGet,
		"/api/admin/v1/backends/"+backend.ID+"/models?unknown=1", "", nil, fixture.session)
	assertErrorCode(t, badQuery, http.StatusBadRequest, "validation_failed")

	events := serve(t, fixture.handler, http.MethodGet,
		"/api/admin/v1/backends/"+backend.ID+"/health-events?limit=1", "", nil, fixture.session)
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"reason_code":"probe_ok"`) {
		t.Fatalf("health events = %d %s", events.Code, events.Body.String())
	}

	var newOriginRequests atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		newOriginRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(other.Close)
	for _, enabled := range []bool{true, false} {
		changed := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/backends/"+backend.ID,
			`{"revision":1,"base_url":`+quoteJSON(other.URL)+`,"enabled":`+strconv.FormatBool(enabled)+`}`, mutationHeaders, fixture.session, fixture.csrf)
		assertErrorCode(t, changed, http.StatusBadRequest, "validation_failed")
		if newOriginRequests.Load() != 0 || !strings.Contains(changed.Body.String(), "无鉴权") {
			t.Fatal("new origin must be rejected before probing, with actionable guidance")
		}
	}
	renamed := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/backends/"+backend.ID, `{
        "revision":1,"name":"api-vllm-renamed","base_url":`+quoteJSON(upstream.URL+"/v1/")+`
    }`, mutationHeaders, fixture.session, fixture.csrf)
	if renamed.Code != http.StatusOK || strings.Contains(renamed.Body.String(), bearer) {
		t.Fatalf("rename = %d %s", renamed.Code, renamed.Body.String())
	}
	if err := json.Unmarshal(renamed.Body.Bytes(), &backend); err != nil {
		t.Fatal(err)
	}
	if backend.Name != "api-vllm-renamed" || backend.Revision != 2 {
		t.Fatalf("renamed Backend = %+v", backend)
	}
	stale := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/backends/"+backend.ID,
		`{"revision":1,"name":"stale"}`, mutationHeaders, fixture.session, fixture.csrf)
	assertErrorCode(t, stale, http.StatusConflict, "revision_conflict")
	wrongMethod := serve(t, fixture.handler, http.MethodPut, "/api/admin/v1/backends/"+backend.ID, `{}`, mutationHeaders, fixture.session, fixture.csrf)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")

	deleted := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/backends/"+backend.ID,
		`{"revision":`+strconv.FormatInt(backend.Revision, 10)+`}`, mutationHeaders, fixture.session, fixture.csrf)
	if deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
		t.Fatalf("delete = %d %q", deleted.Code, deleted.Body.String())
	}
	missing := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/backends/"+backend.ID, "", nil, fixture.session)
	assertErrorCode(t, missing, http.StatusNotFound, "backend_not_found")

	var actorCount int
	if err := fixture.store.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE actor_admin_id IS NOT NULL AND event_type LIKE 'backend.%'`).Scan(&actorCount); err != nil {
		t.Fatal(err)
	}
	if actorCount < 3 {
		t.Fatalf("attributed Backend audit count = %d", actorCount)
	}
}

func TestBackendAPIRejectsUnknownJSONAndUnsafeCredentials(t *testing.T) {
	fixture := newBackendHTTPFixture(t)
	defer fixture.store.Close()
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test",
	}
	unknown := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/backends", `{
        "name":"bad","base_url":"http://localhost:8000","provider":"auto","enabled":false,"extra":true
    }`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, unknown, http.StatusBadRequest, "invalid_json")
	secretWithNone := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/backends", `{
        "name":"bad","base_url":"http://localhost:8000","provider":"auto","enabled":false,
        "credential":{"type":"none","secret":"must-not-be-here"}
    }`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, secretWithNone, http.StatusBadRequest, "validation_failed")
	emptyPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/backends/missing",
		`{"revision":1}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, emptyPatch, http.StatusBadRequest, "validation_failed")
	nullPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/backends/missing",
		`{"revision":1,"name":null}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, nullPatch, http.StatusBadRequest, "invalid_json")
	unknownPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/backends/missing",
		`{"revision":1,"unexpected":true}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, unknownPatch, http.StatusBadRequest, "invalid_json")
}

func newBackendHTTPFixture(t *testing.T) backendHTTPFixture {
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
	repository, err := catalog.NewRepository(database.DB(), bytes.Repeat([]byte{0x3f}, 32))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	prober, err := backendservice.NewProber(backendservice.Options{})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	health, err := backendservice.NewActiveHealthService(repository, prober, backendservice.ActiveHealthOptions{})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	discovery, err := backendservice.NewActiveDiscoveryService(repository, prober)
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	management, err := backendservice.NewManagementService(repository, prober, health, discovery)
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	handler := NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, Backends: management})
	return backendHTTPFixture{
		handler: handler, store: database,
		session: &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token},
		csrf:    &http.Cookie{Name: CSRFCookieName, Value: setup.Session.CSRFToken},
	}
}
