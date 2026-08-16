package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := load("", noEnvironment)
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	if got, want := cfg.Listeners.Admin.Address, "127.0.0.1:9090"; got != want {
		t.Fatalf("admin address = %q, want %q", got, want)
	}
	if !cfg.Listeners.OpenAI.Enabled || !cfg.Listeners.Anthropic.Enabled {
		t.Fatal("inference listeners must be enabled by default")
	}
	if got, want := cfg.Server.ShutdownTimeout, 15*time.Second; got != want {
		t.Fatalf("shutdown timeout = %v, want %v", got, want)
	}
	if got, want := cfg.Security.SessionAbsoluteTTL, 12*time.Hour; got != want {
		t.Fatalf("session absolute TTL = %v, want %v", got, want)
	}
	if got, want := cfg.Security.SessionIdleTTL, 30*time.Minute; got != want {
		t.Fatalf("session idle TTL = %v, want %v", got, want)
	}
	if cfg.Security.SessionCookieSecure {
		t.Fatal("Secure cookie must require explicit configuration")
	}
}

func TestLoadYAMLAndEnvironmentOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	contents := []byte(`
database:
  path: /var/lib/tokenmanager/tokenmanager.db
listeners:
  admin:
    address: 127.0.0.1:19090
  anthropic:
    enabled: false
server:
  shutdown_timeout: 30s
logging:
  level: warn
`)
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{
		"TOKENMANAGER_DATABASE_PATH":  "/tmp/overridden.db",
		"TOKENMANAGER_OPENAI_ADDRESS": "127.0.0.1:19091",
		"TOKENMANAGER_LOG_LEVEL":      "debug",
	}
	cfg, err := load(path, func(name string) (string, bool) {
		value, ok := environment[name]
		return value, ok
	})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if got, want := cfg.Database.Path, "/tmp/overridden.db"; got != want {
		t.Fatalf("database path = %q, want %q", got, want)
	}
	if got, want := cfg.Listeners.Admin.Address, "127.0.0.1:19090"; got != want {
		t.Fatalf("admin address = %q, want %q", got, want)
	}
	if got, want := cfg.Listeners.OpenAI.Address, "127.0.0.1:19091"; got != want {
		t.Fatalf("openai address = %q, want %q", got, want)
	}
	if cfg.Listeners.Anthropic.Enabled {
		t.Fatal("anthropic listener should be disabled by YAML")
	}
	if got, want := cfg.Logging.Level, "debug"; got != want {
		t.Fatalf("log level = %q, want %q", got, want)
	}
	if got, want := cfg.Server.ShutdownTimeout, 30*time.Second; got != want {
		t.Fatalf("shutdown timeout = %v, want %v", got, want)
	}
}

func TestLoadRejectsUnknownFieldsAndExtraDocuments(t *testing.T) {
	for name, contents := range map[string]string{
		"unknown":              "database:\n  typo: value\n",
		"removed remote setup": "security:\n  allow_remote_setup: true\n",
		"multiple":             "logging:\n  level: info\n---\nlogging:\n  level: debug\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := load(path, noEnvironment); err == nil {
				t.Fatal("load unexpectedly succeeded")
			}
		})
	}
}

func TestEnvironmentParseErrorNamesVariable(t *testing.T) {
	_, err := load("", func(name string) (string, bool) {
		if name == "TOKENMANAGER_ADMIN_ENABLED" {
			return "sometimes", true
		}
		return "", false
	})
	if err == nil || !strings.Contains(err.Error(), "TOKENMANAGER_ADMIN_ENABLED") {
		t.Fatalf("error = %v, want environment variable name", err)
	}
}

func TestValidateRejectsDuplicateEnabledListeners(t *testing.T) {
	cfg := Default()
	cfg.Listeners.OpenAI.Address = cfg.Listeners.Admin.Address
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("Validate() error = %v, want duplicate error", err)
	}
}

func TestValidateRejectsEveryNonLoopbackAdminListener(t *testing.T) {
	for _, address := range []string{"0.0.0.0:9090", "192.168.1.20:9090", "[::]:9090"} {
		for _, secure := range []bool{false, true} {
			t.Run(address+"/secure="+strconv.FormatBool(secure), func(t *testing.T) {
				cfg := Default()
				cfg.Listeners.Admin.Address = address
				cfg.Security.SessionCookieSecure = secure
				if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "loopback") {
					t.Fatalf("Validate error = %v, want unconditional loopback requirement", err)
				}
			})
		}
	}
}

func TestValidateAcceptsLoopbackAdminHosts(t *testing.T) {
	for _, address := range []string{"127.0.0.1:9090", "127.0.0.2:9090", "localhost:9090", "[::1]:9090"} {
		cfg := Default()
		cfg.Listeners.Admin.Address = address
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate(%q): %v", address, err)
		}
	}
}

func TestValidateRejectsSetupTokenDatabasePathCollision(t *testing.T) {
	cfg := Default()
	cfg.Database.Path = filepath.Join(t.TempDir(), "shared")
	cfg.Security.SetupTokenPath = cfg.Database.Path
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("Validate error = %v, want path collision", err)
	}
}

func noEnvironment(string) (string, bool) { return "", false }
