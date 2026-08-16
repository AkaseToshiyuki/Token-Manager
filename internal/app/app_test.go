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

	"github.com/AkaseToshiyuki/TokenManager/internal/config"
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
	assertHTTPStatus(t, "http://"+addresses["openai"]+"/v1/models", http.StatusNotImplemented)

	request, err := http.NewRequest(http.MethodPost, "http://"+addresses["anthropic"]+"/v1/messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST anthropic placeholder: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotImplemented {
		t.Fatalf("anthropic status = %d, want 501", response.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := application.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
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
