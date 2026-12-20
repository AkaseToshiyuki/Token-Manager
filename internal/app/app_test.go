package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
	"github.com/AkaseToshiyuki/TokenManager/internal/security/masterkey"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestAppStartsThreeListenersAndServesProbes(t *testing.T) {
	cfg := testConfig(t)
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer application.Close()
	if err := application.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case <-application.healthMonitor.Done():
		t.Fatal("health monitor stopped during startup")
	default:
	}
	select {
	case <-application.discoveryMonitor.Done():
		t.Fatal("discovery monitor stopped during startup")
	default:
	}

	addresses := application.Addresses()
	if len(addresses) != 3 {
		t.Fatalf("address count = %d, want 3", len(addresses))
	}
	assertHTTPStatus(t, "http://"+addresses["admin"]+"/healthz", http.StatusOK)
	assertHTTPStatus(t, "http://"+addresses["admin"]+"/api/admin/v1/setup/status", http.StatusOK)
	response := assertHTTPStatus(t, "http://"+addresses["admin"]+"/readyz", http.StatusOK)
	if response.Header.Get("X-Request-ID") == "" {
		t.Fatal("ready response has no request ID")
	}
	response = assertHTTPStatus(t, "http://"+addresses["openai"]+"/v1/models", http.StatusUnauthorized)
	if response.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("models WWW-Authenticate = %q", response.Header.Get("WWW-Authenticate"))
	}

	request, err := http.NewRequest(http.MethodPost, "http://"+addresses["anthropic"]+"/v1/messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST anthropic placeholder: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("anthropic status = %d, want 400", response.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := application.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-application.healthMonitor.Done():
	default:
		t.Fatal("Shutdown returned before health monitor stopped")
	}
	select {
	case <-application.discoveryMonitor.Done():
	default:
		t.Fatal("Shutdown returned before discovery monitor stopped")
	}
}

func TestModelsListenersUseAPIKeyACLAndLiveCatalog(t *testing.T) {
	for _, layout := range []string{"separate", "shared"} {
		t.Run(layout, func(t *testing.T) {
			cfg := testConfig(t)
			if layout == "shared" {
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				cfg.Listeners.OpenAI.Address = l.Addr().String()
				cfg.Listeners.Anthropic.Address = l.Addr().String()
				l.Close()
			}
			cfg.Listeners.Anthropic.ModelAliases = []config.AnthropicModelAlias{
				{ID: "claude-compat@granted", Model: "chat/granted"},
				{ID: "claude-compat@private", Model: "chat/not-granted"},
			}
			testModelListeners(t, cfg)
		})
	}
}

func testModelListeners(t *testing.T, cfg config.Config) {
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer application.Close()

	observedAt := time.Now().UTC().Add(-time.Second)
	backend, err := application.catalog.CreateFromVerifiedProbe(context.Background(), catalog.CreateVerifiedBackendInput{
		Name: "integration-vllm", BaseURL: "http://localhost:8800", ConfiguredProvider: catalog.ProviderAuto,
		Credential: catalog.NoCredential(),
		Probe: catalog.VerifiedProbeSnapshot{
			ObservedAt: observedAt, EffectiveProvider: catalog.ProviderVLLM,
			ProviderConfidence: catalog.ConfidenceHigh, HealthState: catalog.HealthHealthy,
			LatencyMillis: 12, ReasonCode: catalog.ReasonProbeOK,
			Models: catalog.ModelDiscoveryResult{Complete: true, Models: []catalog.DiscoveredModel{
				{UpstreamModelID: "private-upstream-model", MetadataJSON: `{}`},
			}},
			ProviderEvidence: []catalog.ProviderEvidence{{
				Provider: catalog.ProviderVLLM, Source: catalog.EvidenceSourceVersion,
				Code: catalog.EvidenceCodeVLLMVersion, Confidence: catalog.ConfidenceHigh,
				ObservedAt: observedAt, Summary: "vLLM version contract matched",
			}},
		},
	})
	if err != nil {
		t.Fatalf("create verified Backend: %v", err)
	}
	physical, err := application.catalog.ListModels(context.Background(), backend.ID)
	if err != nil || len(physical) != 1 {
		t.Fatalf("list PhysicalModels = %+v, %v", physical, err)
	}
	granted, err := application.catalog.CreateLogicalModel(context.Background(), catalog.CreateLogicalModelInput{
		Name: "chat/granted", Enabled: true, Targets: []catalog.RouteTargetInput{{
			PhysicalModelID: physical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
		}},
	})
	if err != nil {
		t.Fatalf("create granted LogicalModel: %v", err)
	}
	if _, err := application.catalog.CreateLogicalModel(context.Background(), catalog.CreateLogicalModelInput{
		Name: "chat/not-granted", Enabled: true, Targets: []catalog.RouteTargetInput{{
			PhysicalModelID: physical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
		}},
	}); err != nil {
		t.Fatalf("create ungranted LogicalModel: %v", err)
	}
	issued, err := application.apiKeys.Create(context.Background(), apikey.CreateInput{
		Name: "integration-client", Priority: 3, Scopes: []apikey.Scope{apikey.ScopeOpenAI},
		ModelGrants: []string{granted.ID},
	})
	if err != nil {
		t.Fatalf("create API Key: %v", err)
	}
	defer apikey.Clear(issued.Raw)
	if err := application.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	claude, err := application.apiKeys.Create(context.Background(), apikey.CreateInput{
		Name: "claude-client", Priority: 3, Scopes: []apikey.Scope{apikey.ScopeClaude}, ModelGrants: []string{granted.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer apikey.Clear(claude.Raw)
	for _, tc := range []struct {
		listener, auth, path string
		key                  []byte
		status               int
		want                 string
	}{
		{"openai", "bearer", "", issued.Raw, 200, `"id":"chat/granted"`},
		{"openai", "bearer", "/claude-compat@granted", issued.Raw, 404, "model_not_found"},
		{"openai", "bearer", "", claude.Raw, 403, ""},
		{"anthropic", "x-api-key", "", issued.Raw, 403, "permission_error"},
		{"anthropic", "bearer", "?limit=1000", issued.Raw, 403, "permission_error"},
		{"anthropic", "bearer", "?limit=1000", claude.Raw, 200, `"id":"claude-compat@granted"`},
		{"anthropic", "x-api-key", "?limit=1", claude.Raw, 200, `"id":"claude-compat@granted"`},
		{"anthropic", "x-api-key", "/claude-compat%40granted", claude.Raw, 200, `"display_name":"chat/granted"`},
		{"anthropic", "x-api-key", "/chat%2Fgranted", claude.Raw, 200, `"id":"claude-compat@granted"`},
		{"anthropic", "x-api-key", "/claude-compat@private", claude.Raw, 404, "not_found_error"},
	} {
		request, err := http.NewRequest(http.MethodGet, "http://"+application.Addresses()[tc.listener]+"/v1/models"+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.auth == "bearer" {
			if tc.listener == "anthropic" {
				request.Header.Set("anthropic-version", "2023-06-01")
			}
			request.Header.Set("Authorization", "Bearer "+string(tc.key))
		} else {
			request.Header.Set("x-api-key", string(tc.key))
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != tc.status || !strings.Contains(string(contents), tc.want) {
			t.Fatalf("%s models%s: %d %s %v", tc.listener, tc.path, response.StatusCode, contents, err)
		}
		for _, forbidden := range []string{"chat/not-granted", "claude-compat@private", "private-upstream-model", "integration-vllm", "localhost:8800", granted.ID} {
			if strings.Contains(string(contents), forbidden) {
				t.Fatalf("models response leaked %q", forbidden)
			}
		}
	}

}

func TestAppRejectsRemoteAdminBindingEvenWithSecureCookie(t *testing.T) {
	cfg := testConfig(t)
	cfg.Listeners.Admin.Address = "0.0.0.0:0"
	cfg.Security.SessionCookieSecure = true
	application, err := New(context.Background(), cfg, discardLogger())
	if application != nil {
		application.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("New error = %v, want unconditional loopback refusal", err)
	}
}

func TestAppRejectsSetupTokenDatabasePathCollision(t *testing.T) {
	cfg := testConfig(t)
	cfg.Security.SetupTokenPath = cfg.Database.Path
	application, err := New(context.Background(), cfg, discardLogger())
	if application != nil {
		application.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("New error = %v, want setup/database path collision", err)
	}
}

func TestAppInitializesDefaultMasterKeyAndCatalog(t *testing.T) {
	cfg := testConfig(t)
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer application.Close()
	if application.catalog == nil || application.healthMonitor == nil || application.discoveryMonitor == nil {
		t.Fatal("New did not retain Backend catalog and monitor services")
	}
	path := filepath.Join(filepath.Dir(application.store.Path()), "master-key")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read default master key: %v", err)
	}
	if len(contents) != masterkey.Size {
		t.Fatalf("master key length = %d, want %d", len(contents), masterkey.Size)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("master key mode = %04o, want 0600", info.Mode().Perm())
	}
	var keyID string
	if err := application.store.DB().QueryRow("SELECT value FROM system_metadata WHERE key = ?", masterkey.MetadataKey).Scan(&keyID); err != nil {
		t.Fatalf("read master key id: %v", err)
	}
	if len(keyID) != 32 {
		t.Fatalf("master key id length = %d, want 32", len(keyID))
	}
}

func TestAppMonitorStartupFailureKeepsReadinessFalseAndBindsNoListeners(t *testing.T) {
	cfg := testConfig(t)
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	if err := application.store.Close(); err != nil {
		t.Fatal(err)
	}
	err = application.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "start Backend health monitor") {
		t.Fatalf("Start error = %v, want monitor startup failure", err)
	}
	if application.Ready() {
		t.Fatal("application became ready after monitor startup failure")
	}
	for name, address := range application.Addresses() {
		connection, dialErr := net.DialTimeout("tcp", address, 25*time.Millisecond)
		if dialErr == nil {
			connection.Close()
			t.Fatalf("listener %s remained bound at %s", name, address)
		}
	}
}

func TestAppRejectsMasterKeyHardLinkCollisions(t *testing.T) {
	t.Run("setup token", func(t *testing.T) {
		cfg := testConfig(t)
		directory := t.TempDir()
		cfg.Security.SetupTokenPath = filepath.Join(directory, "setup-token")
		cfg.Security.MasterKeyPath = filepath.Join(directory, "master-key")
		if err := os.WriteFile(cfg.Security.SetupTokenPath, make([]byte, masterkey.Size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(cfg.Security.SetupTokenPath, cfg.Security.MasterKeyPath); err != nil {
			t.Fatal(err)
		}
		application, err := New(context.Background(), cfg, discardLogger())
		if application != nil {
			application.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "master_key_path must differ from security.setup_token_path") {
			t.Fatalf("New error = %v, want master/setup hard-link collision", err)
		}
	})

	t.Run("database", func(t *testing.T) {
		directory := t.TempDir()
		databasePath := filepath.Join(directory, "tokenmanager.db")
		database, err := store.Open(context.Background(), databasePath)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.Close(); err != nil {
			t.Fatal(err)
		}
		masterKeyPath := filepath.Join(directory, "master-key")
		if err := os.Link(databasePath, masterKeyPath); err != nil {
			t.Fatal(err)
		}
		cfg := testConfig(t)
		cfg.Database.Path = databasePath
		cfg.Security.MasterKeyPath = masterKeyPath
		cfg.Security.SetupTokenPath = filepath.Join(directory, "setup-token")
		application, err := New(context.Background(), cfg, discardLogger())
		if application != nil {
			application.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "master_key_path must differ from database.path") {
			t.Fatalf("New error = %v, want master/database hard-link collision", err)
		}
	})
}

func TestSameFilePathDetectsHardLinkAliases(t *testing.T) {
	directory := t.TempDir()
	left := filepath.Join(directory, "database")
	right := filepath.Join(directory, "setup-token")
	if err := os.WriteFile(left, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(left, right); err != nil {
		t.Fatal(err)
	}
	collides, err := sameFilePath(left, right)
	if err != nil {
		t.Fatal(err)
	}
	if !collides {
		t.Fatal("hard-linked paths were not detected as the same file")
	}
}

func TestAppReportsPortConflictAndRollsBack(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	cfg := testConfig(t)
	cfg.Listeners.OpenAI.Address = occupied.Addr().String()
	cfg.Listeners.Anthropic.Enabled = false
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer application.Close()
	err = application.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "bind listener openai") {
		t.Fatalf("Start error = %v, want named bind error", err)
	}
	adminAddress := application.Addresses()["admin"]
	connection, dialErr := net.DialTimeout("tcp", adminAddress, 50*time.Millisecond)
	if dialErr == nil {
		connection.Close()
		t.Fatalf("admin listener %s remained bound after startup rollback", adminAddress)
	}
}

func TestRunShutsDownAfterContextCancellation(t *testing.T) {
	cfg := testConfig(t)
	application, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer application.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for !application.Ready() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !application.Ready() {
		t.Fatal("application did not become ready")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(t.TempDir(), "tokenmanager.db")
	cfg.Listeners.Admin.Address = "127.0.0.1:0"
	cfg.Listeners.OpenAI.Address = "127.0.0.1:0"
	cfg.Listeners.Anthropic.Address = "127.0.0.1:0"
	cfg.Server.ShutdownTimeout = 2 * time.Second
	return cfg
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func assertHTTPStatus(t *testing.T, url string, expected int) *http.Response {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	response.Body.Close()
	if response.StatusCode != expected {
		t.Fatalf("GET %s status = %d, want %d", url, response.StatusCode, expected)
	}
	return response
}

func TestSharedInferencePort(t *testing.T) {
	cfg := testConfig(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cfg.Listeners.OpenAI.Address = addr
	cfg.Listeners.Anthropic.Address = addr
	a, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err = a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer a.Shutdown(context.Background())
	if a.Addresses()["openai"] != addr || a.Addresses()["anthropic"] != addr || len(a.listeners) != 2 {
		t.Fatal("shared socket not reported")
	}
	assertHTTPStatus(t, "http://"+addr+"/v1/models", 401)
	assertHTTPStatus(t, "http://"+addr+"/api/admin/v1/auth/session", 404)
	req, _ := http.NewRequest("POST", "http://"+addr+"/v1/messages", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("Claude auth returned %d", resp.StatusCode)
	}
}
