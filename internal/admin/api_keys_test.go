package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

type apiKeyHTTPFixture struct {
	handler    http.Handler
	store      *store.Store
	repository *apikey.Repository
	session    *http.Cookie
	csrf       *http.Cookie
	ownerID    string
}

type issuedAPIKeyResponse struct {
	Resource apiKeyResourceResponse `json:"resource"`
	APIKey   string                 `json:"api_key"`
}

func TestEmptyModelGrantsAreArraysOnCreateAndList(t *testing.T) {
	f := newAPIKeyHTTPFixture(t)
	defer f.store.Close()
	const path = "/api/admin/v1/api-keys"
	headers := map[string]string{"Content-Type": "application/json", CSRFHeaderName: f.csrf.Value}
	created := serve(t, f.handler, http.MethodPost, path,
		`{"name":"no-grants","priority":5,"scopes":["openai"],"model_grants":[],"limits":{}}`,
		headers, f.session, f.csrf)
	if created.Code != http.StatusCreated {
		t.Fatalf("create status: %d", created.Code)
	}
	type wireKey struct {
		Grants json.RawMessage `json:"model_grants"`
	}
	var issued struct{ Resource wireKey }
	if err := json.Unmarshal(created.Body.Bytes(), &issued); err != nil || string(issued.Resource.Grants) != "[]" {
		t.Fatal("issued resource must encode zero model grants as []")
	}
	listed := serve(t, f.handler, http.MethodGet, path, "", nil, f.session)
	var list struct{ Items []wireKey }
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &list) != nil ||
		len(list.Items) != 1 || string(list.Items[0].Grants) != "[]" {
		t.Fatal("listed resource must encode zero model grants as []")
	}
}

func TestOwnerInferenceListeners(t *testing.T) {
	f := newAPIKeyHTTPFixture(t)
	defer f.store.Close()
	const path = "/api/admin/v1/inference-listeners"
	if serve(t, f.handler, http.MethodGet, path, "", nil).Code != http.StatusUnauthorized {
		t.Fatal("anonymous listener metadata should be denied")
	}
	got := serve(t, f.handler, http.MethodGet, path, "", nil, f.session)
	var v map[string]*inferenceListener
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &v) != nil || len(v) != 2 ||
		v["openai"] == nil || *v["openai"] != (inferenceListener{Port: 19091}) || v["claude"] != nil {
		t.Fatal("expected configured OpenAI port, wildcard host and disabled Claude listener")
	}
}

func TestAPIKeyManagementAPIAllowsExplicitOwnerReveal(t *testing.T) {
	fixture := newAPIKeyHTTPFixture(t)
	defer fixture.store.Close()
	mutationHeaders := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}

	unauthenticated := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/api-keys", "", nil)
	assertErrorCode(t, unauthenticated, http.StatusUnauthorized, "unauthorized")
	missingCSRF := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys", `{
        "name":"team-agent","priority":3,"scopes":["openai"],"model_grants":["model-a"],"limits":{}
    }`, map[string]string{"Content-Type": "application/json"}, fixture.session, fixture.csrf)
	assertErrorCode(t, missingCSRF, http.StatusForbidden, "csrf_invalid")

	expiresAt := time.Now().Add(time.Hour).UnixMilli()
	createdResponse := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys", `{
        "name":"team-agent","priority":3,"scopes":["openai"],"model_grants":["model-a"],
        "expires_at":`+strconv.FormatInt(expiresAt, 10)+`,"limits":{"max_concurrency":4}
    }`, mutationHeaders, fixture.session, fixture.csrf)
	if createdResponse.Code != http.StatusCreated {
		t.Fatalf("create API Key status = %d", createdResponse.Code)
	}
	assertSecretResponseHeaders(t, createdResponse)
	var created issuedAPIKeyResponse
	if err := json.Unmarshal(createdResponse.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Resource.ID == "" || created.Resource.Revision != 1 || created.Resource.Priority != 3 ||
		created.Resource.Limits.MaxConcurrency != float64(4) ||
		!strings.HasPrefix(created.APIKey, "tm_live_") {
		t.Fatalf("created API Key resource = %+v", created.Resource)
	}
	rawCreated := []byte(created.APIKey)
	defer apikey.Clear(rawCreated)

	listed := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/api-keys", "", nil, fixture.session)
	if listed.Code != http.StatusOK || strings.Contains(listed.Body.String(), created.APIKey) ||
		strings.Contains(listed.Body.String(), `"api_key"`) || !strings.Contains(listed.Body.String(), created.Resource.Prefix) {
		t.Fatalf("ordinary list response exposed or omitted API Key metadata: status=%d", listed.Code)
	}
	got := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/api-keys/"+created.Resource.ID, "", nil, fixture.session)
	if got.Code != http.StatusOK || strings.Contains(got.Body.String(), created.APIKey) || strings.Contains(got.Body.String(), `"api_key"`) {
		t.Fatalf("ordinary get response exposed API Key: status=%d", got.Code)
	}

	missingRevealCSRF := serve(t, fixture.handler, http.MethodPost,
		"/api/admin/v1/api-keys/"+created.Resource.ID+"/reveal", `{}`,
		map[string]string{"Content-Type": "application/json"}, fixture.session, fixture.csrf)
	assertErrorCode(t, missingRevealCSRF, http.StatusForbidden, "csrf_invalid")
	wrongRevealMethod := serve(t, fixture.handler, http.MethodGet,
		"/api/admin/v1/api-keys/"+created.Resource.ID+"/reveal", "", nil, fixture.session)
	assertErrorCode(t, wrongRevealMethod, http.StatusMethodNotAllowed, "method_not_allowed")
	revealedResponse := serve(t, fixture.handler, http.MethodPost,
		"/api/admin/v1/api-keys/"+created.Resource.ID+"/reveal", `{}`,
		mutationHeaders, fixture.session, fixture.csrf)
	if revealedResponse.Code != http.StatusOK {
		t.Fatalf("reveal API Key status = %d", revealedResponse.Code)
	}
	assertSecretResponseHeaders(t, revealedResponse)
	var revealed issuedAPIKeyResponse
	if err := json.Unmarshal(revealedResponse.Body.Bytes(), &revealed); err != nil {
		t.Fatal(err)
	}
	if revealed.APIKey != created.APIKey || revealed.Resource.ID != created.Resource.ID {
		t.Fatal("explicit reveal did not return the current API Key")
	}

	nullPatch := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/api-keys/"+created.Resource.ID,
		`{"revision":1,"name":null}`, mutationHeaders, fixture.session, fixture.csrf)
	assertErrorCode(t, nullPatch, http.StatusBadRequest, "invalid_json")
	patched := serve(t, fixture.handler, http.MethodPatch, "/api/admin/v1/api-keys/"+created.Resource.ID,
		`{"revision":1,"priority":0,"expires_at":null}`, mutationHeaders, fixture.session, fixture.csrf)
	if patched.Code != http.StatusOK || strings.Contains(patched.Body.String(), created.APIKey) {
		t.Fatalf("patch API Key status = %d", patched.Code)
	}
	var patchedResource apiKeyResourceResponse
	if err := json.Unmarshal(patched.Body.Bytes(), &patchedResource); err != nil {
		t.Fatal(err)
	}
	if patchedResource.Revision != 2 || patchedResource.Priority != 0 || patchedResource.ExpiresAt != nil {
		t.Fatalf("patched API Key resource = %+v", patchedResource)
	}

	rotatedResponse := serve(t, fixture.handler, http.MethodPost,
		"/api/admin/v1/api-keys/"+created.Resource.ID+"/rotate",
		`{"revision":2,"overlap_seconds":0}`, mutationHeaders, fixture.session, fixture.csrf)
	if rotatedResponse.Code != http.StatusOK {
		t.Fatalf("rotate API Key status = %d", rotatedResponse.Code)
	}
	assertSecretResponseHeaders(t, rotatedResponse)
	var rotated issuedAPIKeyResponse
	if err := json.Unmarshal(rotatedResponse.Body.Bytes(), &rotated); err != nil {
		t.Fatal(err)
	}
	if rotated.APIKey == "" || rotated.APIKey == created.APIKey || rotated.Resource.Revision != 3 {
		t.Fatal("rotate did not return a distinct current API Key")
	}
	rawRotated := []byte(rotated.APIKey)
	defer apikey.Clear(rawRotated)
	if _, err := fixture.repository.Authenticate(context.Background(), rawCreated); !errors.Is(err, apikey.ErrInvalidAPIKey) {
		t.Fatalf("zero-overlap old credential error = %v", err)
	}
	if _, err := fixture.repository.Authenticate(context.Background(), rawRotated); err != nil {
		t.Fatalf("rotated credential authentication error = %v", err)
	}

	revealedResponse = serve(t, fixture.handler, http.MethodPost,
		"/api/admin/v1/api-keys/"+created.Resource.ID+"/reveal", `{}`,
		mutationHeaders, fixture.session, fixture.csrf)
	if revealedResponse.Code != http.StatusOK {
		t.Fatalf("rotated reveal status = %d", revealedResponse.Code)
	}
	if err := json.Unmarshal(revealedResponse.Body.Bytes(), &revealed); err != nil {
		t.Fatal(err)
	}
	if revealed.APIKey != rotated.APIKey {
		t.Fatal("reveal returned an obsolete rotated credential")
	}

	deleted := serve(t, fixture.handler, http.MethodDelete, "/api/admin/v1/api-keys/"+created.Resource.ID,
		`{"revision":3}`, mutationHeaders, fixture.session, fixture.csrf)
	if deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
		t.Fatalf("revoke API Key = %d %q", deleted.Code, deleted.Body.String())
	}
	revokedReveal := serve(t, fixture.handler, http.MethodPost,
		"/api/admin/v1/api-keys/"+created.Resource.ID+"/reveal", `{}`,
		mutationHeaders, fixture.session, fixture.csrf)
	assertErrorCode(t, revokedReveal, http.StatusNotFound, "api_key_not_found")

	var attributedReveals int
	if err := fixture.store.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE actor_admin_id = ? AND event_type = 'api_key.reveal' AND resource_id = ?`,
		fixture.ownerID, created.Resource.ID).Scan(&attributedReveals); err != nil {
		t.Fatal(err)
	}
	if attributedReveals != 2 {
		t.Fatalf("attributed reveal audit count = %d, want 2", attributedReveals)
	}
}

func TestAPIKeyManagementAPIRejectsNonOwnerAndStrictInvalidRequests(t *testing.T) {
	fixture := newAPIKeyHTTPFixture(t)
	defer fixture.store.Close()
	if _, err := fixture.store.DB().Exec(`
INSERT INTO admin_users (
    id, username, display_name, role, password_hash, active,
    password_changed_at, created_at, updated_at
) VALUES ('backup-owner', 'backup', 'Backup', 'owner', 'test-hash', 1, 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`
UPDATE admin_users SET role = 'admin', updated_at = updated_at + 1 WHERE id = ?`, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	forbidden := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/api-keys", "", nil, fixture.session)
	assertErrorCode(t, forbidden, http.StatusForbidden, "owner_required")

	if _, err := fixture.store.DB().Exec(`
UPDATE admin_users SET role = 'owner', updated_at = updated_at + 1 WHERE id = ?`, fixture.ownerID); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{
		"Content-Type": "application/json", CSRFHeaderName: fixture.csrf.Value,
		"Origin": "http://tokenmanager.test", "Sec-Fetch-Site": "same-origin",
	}
	unknown := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys",
		`{"name":"bad","priority":1,"scopes":["openai"],"model_grants":[],"limits":{},"extra":true}`,
		headers, fixture.session, fixture.csrf)
	assertErrorCode(t, unknown, http.StatusBadRequest, "invalid_json")
	invalidScope := serve(t, fixture.handler, http.MethodPost, "/api/admin/v1/api-keys",
		`{"name":"bad","priority":1,"scopes":[],"model_grants":[],"limits":{}}`,
		headers, fixture.session, fixture.csrf)
	assertErrorCode(t, invalidScope, http.StatusBadRequest, "validation_failed")
	badQuery := serve(t, fixture.handler, http.MethodGet, "/api/admin/v1/api-keys?secret=true", "", nil, fixture.session)
	assertErrorCode(t, badQuery, http.StatusBadRequest, "validation_failed")
	wrongMethod := serve(t, fixture.handler, http.MethodPut, "/api/admin/v1/api-keys/missing", `{}`, headers, fixture.session, fixture.csrf)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")
}

func assertSecretResponseHeaders(t *testing.T, response interface {
	Header() http.Header
}) {
	t.Helper()
	headers := response.Header()
	if headers.Get("Cache-Control") != "no-store" || headers.Get("Pragma") != "no-cache" ||
		headers.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("unsafe API Key response cache headers: %v", headers)
	}
}

func newAPIKeyHTTPFixture(t *testing.T) apiKeyHTTPFixture {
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
INSERT INTO logical_models (
    id, name, description, enabled, revision, created_at, updated_at
) VALUES ('model-a', 'model-a', '', 1, 1, 1, 1)`); err != nil {
		database.Close()
		t.Fatal(err)
	}
	repository, err := apikey.NewRepository(database.DB(), bytes.Repeat([]byte{0x7a}, 32))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	return apiKeyHTTPFixture{
		handler: NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, APIKeys: repository, InferenceAddresses: func() map[string]string {
			return map[string]string{"openai": "[::]:19091", "admin": "127.0.0.1:9394"}
		}}),
		store: database, repository: repository, ownerID: setup.User.ID,
		session: &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token},
		csrf:    &http.Cookie{Name: CSRFCookieName, Value: setup.Session.CSRFToken},
	}
}
