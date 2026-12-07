package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestUsageManagementAPIRequiresOwnerAndReturnsNoStoreReport(t *testing.T) {
	fixture := newUsageHTTPFixture(t)
	defer fixture.database.Close()
	from := fixture.now.Add(-time.Minute).UnixMilli()
	to := fixture.now.Add(time.Minute).UnixMilli()
	path := "/api/admin/v1/usage?from=" + strconv.FormatInt(from, 10) +
		"&to=" + strconv.FormatInt(to, 10) + "&bucket=minute"

	unauthorized := serve(t, fixture.handler, http.MethodGet, path, "", nil)
	assertErrorCode(t, unauthorized, http.StatusUnauthorized, "unauthorized")
	response := serve(t, fixture.handler, http.MethodGet, path, "", nil, fixture.session)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("usage response=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	var report metering.UsageReport
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary.Requests != 1 || report.Summary.TotalTokens != 7 || len(report.Series) != 3 ||
		len(report.ByAPIKey) != 1 || report.ByAPIKey[0].Name != "Dashboard Key" ||
		len(report.ByBackend) != 1 || report.ByBackend[0].Name != "Internal Backend" {
		t.Fatalf("usage report=%+v", report)
	}
	for _, secret := range []string{"AbCdEfGhIjKlMnOp", "http://127.0.0.1:8000", "private-prompt"} {
		if strings.Contains(response.Body.String(), secret) {
			t.Fatalf("usage response leaked %q", secret)
		}
	}

	invalid := serve(t, fixture.handler, http.MethodGet, path+"&from=1", "", nil, fixture.session)
	assertErrorCode(t, invalid, http.StatusBadRequest, "validation_failed")
	unknown := serve(t, fixture.handler, http.MethodGet, path+"&api_key_id=missing-key", "", nil, fixture.session)
	assertErrorCode(t, unknown, http.StatusNotFound, "usage_filter_not_found")
	wrongMethod := serve(t, fixture.handler, http.MethodPost, path, `{}`, map[string]string{"Content-Type": "application/json"}, fixture.session)
	assertErrorCode(t, wrongMethod, http.StatusMethodNotAllowed, "method_not_allowed")
}

type usageHTTPFixture struct {
	handler  http.Handler
	database *store.Store
	session  *http.Cookie
	now      time.Time
}

func newUsageHTTPFixture(t *testing.T) usageHTTPFixture {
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
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
         VALUES ('backend-usage', 'Internal Backend', 'http://127.0.0.1:8000', 'auto', 0, 1, 1, 1)`,
		`INSERT INTO physical_models(id, backend_id, upstream_model_id, availability, first_seen_at, last_seen_at)
         VALUES ('physical-usage', 'backend-usage', 'physical-secret', 'available', 1, 1)`,
		`INSERT INTO logical_models(id, name, enabled, revision, created_at, updated_at)
         VALUES ('logical-usage', 'logical/chat', 1, 1, 1, 1)`,
		`INSERT INTO api_keys(id, name, public_id, priority, status, revision, created_at, updated_at)
         VALUES ('key-usage', 'Dashboard Key', 'AbCdEfGhIjKlMnOp', 3, 'active', 1, 1, 1)`,
	}
	for _, statement := range statements {
		if _, err := database.DB().Exec(statement); err != nil {
			database.Close()
			t.Fatal(err)
		}
	}
	now := time.UnixMilli(1_700_000_000_000).UTC()
	repository, err := metering.NewRepository(database.DB(), metering.WithClock(func() time.Time { return now }))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	request, err := repository.BeginRequest(context.Background(), metering.BeginRequestInput{
		APIKeyID: "key-usage", APIKeyRevision: 1, Protocol: metering.ProtocolOpenAI,
		Endpoint: metering.EndpointChatCompletions, LogicalModelID: "logical-usage", Priority: 3,
		AcceptedAt: now.Add(-20 * time.Millisecond),
	})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	attempt, err := repository.BeginAttempt(context.Background(), metering.BeginAttemptInput{
		RequestID: request.ID, BackendID: "backend-usage", BackendRevision: 1, PhysicalModelID: "physical-usage",
	})
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	first := now.Add(10 * time.Millisecond)
	if err := repository.Finalize(context.Background(), metering.FinalizeInput{
		RequestID: request.ID, AttemptID: attempt.ID, Status: metering.StatusSucceeded,
		HTTPStatus: 200, FirstTokenAt: &first, CompletedAt: now.Add(20 * time.Millisecond),
		Usage:          &metering.Usage{InputTokens: 5, OutputTokens: 2, Source: metering.UsageUpstream, Accuracy: metering.UsageExact},
		TimingAccuracy: metering.TimingExact,
	}); err != nil {
		database.Close()
		t.Fatal(err)
	}
	handler := NewHandler(authService, Options{MaxJSONBodyBytes: 64 << 10, Metering: repository})
	return usageHTTPFixture{
		handler: handler, database: database, now: now,
		session: &http.Cookie{Name: SessionCookieName, Value: setup.Session.Token},
	}
}

func TestKeyActivityRollingWindowAndLastUse(t *testing.T) {
	f := newUsageHTTPFixture(t)
	defer f.database.Close()
	const path = "/api/admin/v1/key-activity"
	assertErrorCode(t, serve(t, f.handler, "GET", path, "", nil), 401, "unauthorized")
	resp := serve(t, f.handler, "GET", path, "", nil, f.session)
	var got struct {
		Items []metering.KeyActivity `json:"items"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil || len(got.Items) != 1 {
		t.Fatalf("activity %d %v", resp.Code, err)
	}
	first := got.Items[0]
	if first.LastActiveAt == nil || *first.LastActiveAt != f.now.Add(-20*time.Millisecond).UnixMilli() || first.Requests != 1 || first.Tokens != 7 {
		t.Fatalf("activity %+v", first)
	}
	for _, later := range []time.Duration{time.Hour, 25 * time.Hour} {
		repo, err := metering.NewRepository(f.database.DB(), metering.WithClock(func() time.Time { return f.now.Add(later) }))
		if err != nil {
			t.Fatal(err)
		}
		data, err := repo.KeyActivity(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(data) != 1 || data[0].LastActiveAt == nil || *data[0].LastActiveAt != *first.LastActiveAt {
			t.Fatalf("last activity: %+v", data)
		}
		if later == time.Hour && (data[0].Requests != 1 || data[0].Tokens != 7) || later > 24*time.Hour && (data[0].Requests != 0 || data[0].Tokens != 0) {
			t.Fatalf("window: %+v", data)
		}
	}
}
