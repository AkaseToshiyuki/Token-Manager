package config

import (
	"fmt"
	"net/netip"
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
	if cfg.Listeners.OpenAI.Address != "127.0.0.1:9091" || cfg.Listeners.Anthropic.Address != "127.0.0.1:9092" {
		t.Fatalf("inference listeners must default to loopback: %+v", cfg.Listeners)
	}
	if got, want := cfg.Server.ShutdownTimeout, 15*time.Second; got != want {
		t.Fatalf("shutdown timeout = %v, want %v", got, want)
	}
	if cfg.Server.ReadTimeout != 30*time.Second || cfg.Server.WriteIdleTimeout != 30*time.Second {
		t.Fatalf("unsafe omitted deadline defaults: %+v", cfg.Server)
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
	if cfg.Security.MasterKeyPath != "" {
		t.Fatalf("default master key path = %q, want database-relative path", cfg.Security.MasterKeyPath)
	}
}

func TestInferenceListenerExampleAndExplicitOverrides(t *testing.T) {
	example, err := load(filepath.Join("..", "..", "configs", "tokenmanager.example.yaml"), noEnvironment)
	if err != nil || example.Listeners.OpenAI.Address != "127.0.0.1:9091" || example.Listeners.Anthropic.Address != "127.0.0.1:9092" {
		t.Fatalf("unsafe example: %+v, %v", example.Listeners, err)
	}
	path := filepath.Join(t.TempDir(), "existing.yaml")
	if err := os.WriteFile(path, []byte("listeners:\n  openai:\n    address: 0.0.0.0:19091\n  anthropic:\n    address: 192.168.1.20:19092\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	existing, err := load(path, noEnvironment)
	if err != nil || existing.Listeners.OpenAI.Address != "0.0.0.0:19091" || existing.Listeners.Anthropic.Address != "192.168.1.20:19092" {
		t.Fatalf("explicit inference bindings changed: %+v, %v", existing.Listeners, err)
	}
	env, err := load(path, func(key string) (string, bool) {
		overrides := map[string]string{"TOKENMANAGER_OPENAI_ADDRESS": "[::]:29091", "TOKENMANAGER_ANTHROPIC_ADDRESS": "192.168.1.30:29092"}
		value, ok := overrides[key]
		return value, ok
	})
	if err != nil || env.Listeners.OpenAI.Address != "[::]:29091" || env.Listeners.Anthropic.Address != "192.168.1.30:29092" {
		t.Fatalf("explicit inference environment overrides changed: %+v, %v", env.Listeners, err)
	}
}

func TestHTTPDeadlineOverridesAndValidation(t *testing.T) {
	cfg, err := load("", func(name string) (string, bool) {
		values := map[string]string{"TOKENMANAGER_READ_TIMEOUT": "45s", "TOKENMANAGER_WRITE_IDLE_TIMEOUT": "12s"}
		value, ok := values[name]
		return value, ok
	})
	if err != nil || cfg.Server.ReadTimeout != 45*time.Second || cfg.Server.WriteIdleTimeout != 12*time.Second {
		t.Fatalf("deadline overrides: %+v, %v", cfg.Server, err)
	}
	for _, field := range []string{"read_timeout", "write_idle_timeout"} {
		for _, value := range []time.Duration{0, -time.Second} {
			cfg := Default()
			if field == "read_timeout" {
				cfg.Server.ReadTimeout = value
			} else {
				cfg.Server.WriteIdleTimeout = value
			}
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("%s=%v: %v", field, value, err)
			}
		}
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
security:
  master_key_path: /var/lib/tokenmanager/master-key
upstream:
  additional_allowed_cidrs:
    - 203.0.113.0/24
logging:
  level: warn
`)
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{
		"TOKENMANAGER_DATABASE_PATH":            "/tmp/overridden.db",
		"TOKENMANAGER_OPENAI_ADDRESS":           "127.0.0.1:19091",
		"TOKENMANAGER_LOG_LEVEL":                "debug",
		"TOKENMANAGER_MASTER_KEY_PATH":          "/run/tokenmanager/master-key",
		"TOKENMANAGER_ADDITIONAL_ALLOWED_CIDRS": "198.51.100.0/24,2001:db8::/32",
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
	if got, want := cfg.Security.MasterKeyPath, "/run/tokenmanager/master-key"; got != want {
		t.Fatalf("master key path = %q, want %q", got, want)
	}
	prefixes, err := cfg.AdditionalAllowedPrefixes()
	if err != nil {
		t.Fatal(err)
	}
	wantPrefixes := []netip.Prefix{
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("2001:db8::/32"),
	}
	if len(prefixes) != len(wantPrefixes) || prefixes[0] != wantPrefixes[0] || prefixes[1] != wantPrefixes[1] {
		t.Fatalf("additional allowed prefixes = %v, want %v", prefixes, wantPrefixes)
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

func TestValidateRequiresExplicitMasterKeyPathForMemoryDatabase(t *testing.T) {
	cfg := Default()
	cfg.Database.Path = ":memory:"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "master_key_path is required") {
		t.Fatalf("Validate error = %v, want explicit master key path requirement", err)
	}
	cfg.Security.MasterKeyPath = filepath.Join(t.TempDir(), "master-key")
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "setup_token_path is required") {
		t.Fatalf("Validate error = %v, want explicit setup token path requirement", err)
	}
	cfg.Security.SetupTokenPath = filepath.Join(t.TempDir(), "setup-token")
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate with explicit security paths: %v", err)
	}
}

func TestValidateRejectsMasterKeyPathCollisions(t *testing.T) {
	directory := t.TempDir()
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{
			name: "database",
			mutate: func(cfg *Config) {
				cfg.Security.MasterKeyPath = cfg.Database.Path
			},
			want: "database.path",
		},
		{
			name: "setup token",
			mutate: func(cfg *Config) {
				cfg.Security.SetupTokenPath = filepath.Join(directory, "shared")
				cfg.Security.MasterKeyPath = cfg.Security.SetupTokenPath
			},
			want: "setup_token_path",
		},
		{
			name: "implicit setup token",
			mutate: func(cfg *Config) {
				cfg.Security.MasterKeyPath = filepath.Join(filepath.Dir(cfg.Database.Path), "setup-token")
			},
			want: "setup_token_path",
		},
		{
			name: "implicit master key",
			mutate: func(cfg *Config) {
				cfg.Security.SetupTokenPath = filepath.Join(filepath.Dir(cfg.Database.Path), "master-key")
			},
			want: "setup_token_path",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := Default()
			cfg.Database.Path = filepath.Join(directory, test.name, "tokenmanager.db")
			test.mutate(&cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want collision mentioning %q", err, test.want)
			}
		})
	}
}

func TestValidateRejectsMasterKeyPathWhitespace(t *testing.T) {
	cfg := Default()
	cfg.Security.MasterKeyPath = " ./master-key"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "surrounding whitespace") {
		t.Fatalf("Validate error = %v, want surrounding whitespace error", err)
	}
}

func TestAdditionalAllowedPrefixesValidation(t *testing.T) {
	tests := []struct {
		name   string
		values []string
	}{
		{name: "empty entry", values: []string{""}},
		{name: "surrounding whitespace", values: []string{" 203.0.113.0/24"}},
		{name: "host bits", values: []string{"203.0.113.1/24"}},
		{name: "noncanonical ipv6", values: []string{"2001:0db8::/32"}},
		{name: "mapped ipv4", values: []string{"::ffff:192.0.2.0/120"}},
		{name: "not a prefix", values: []string{"203.0.113.4"}},
		{name: "duplicate", values: []string{"203.0.113.0/24", "203.0.113.0/24"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := Default()
			cfg.Upstream.AdditionalAllowedCIDRs = test.values
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "additional_allowed_cidrs") {
				t.Fatalf("Validate error = %v, want allowlist validation failure", err)
			}
		})
	}
}

func TestAdditionalAllowedPrefixesLimitAndCopy(t *testing.T) {
	cfg := Default()
	for index := 0; index < 128; index++ {
		cfg.Upstream.AdditionalAllowedCIDRs = append(
			cfg.Upstream.AdditionalAllowedCIDRs,
			fmt.Sprintf("198.18.%d.0/24", index),
		)
	}
	prefixes, err := cfg.AdditionalAllowedPrefixes()
	if err != nil || len(prefixes) != 128 {
		t.Fatalf("128 prefixes = %d, %v", len(prefixes), err)
	}
	prefixes[0] = netip.Prefix{}
	second, err := cfg.AdditionalAllowedPrefixes()
	if err != nil || !second[0].IsValid() {
		t.Fatalf("returned slice aliases configuration: %v, %v", second[0], err)
	}
	cfg.Upstream.AdditionalAllowedCIDRs = append(cfg.Upstream.AdditionalAllowedCIDRs, "203.0.113.0/24")
	if _, err := cfg.AdditionalAllowedPrefixes(); err == nil || !strings.Contains(err.Error(), "at most 128") {
		t.Fatalf("129 prefixes error = %v, want bounded-list failure", err)
	}
}

func noEnvironment(string) (string, bool) { return "", false }

func TestClaudeOnlyAliases(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"[]", 0},
		{"[{id: 'claude-compat@other', model: 'group/chat'}]", 1},
		{"[{id: 'ordinary', model: 'chat'}]", -1},
		{"[{id: 'claude-compat@a', model: 'a..b'}]", -1},
		{"[{id: 'claude-compat@a', model: 'claude-compat@b'}]", -1},
		{"[{id: 'claude-compat@a', model: 'a'}, {id: 'claude-compat@a', model: 'b'}]", -1},
		{"[{id: 'claude-compat@a', model: 'a'}, {id: 'claude-compat@b', model: 'a'}]", -1},
	} {
		file := filepath.Join(t.TempDir(), "config.yml")
		if err := os.WriteFile(file, []byte("listeners:\n  anthropic:\n    model_aliases: "+tc.value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := load(file, noEnvironment)
		if tc.want < 0 {
			if err == nil {
				t.Errorf("accepted %s", tc.value)
			}
		} else if err != nil || len(cfg.Listeners.Anthropic.ModelAliases) != tc.want || cfg.Listeners.Anthropic.Address != "127.0.0.1:9092" {
			t.Errorf("aliases %s: %+v %v", tc.value, cfg.Listeners.Anthropic, err)
		}
	}
}

func TestAnthropicWebSearchPort(t *testing.T) {
	cfg := Default()
	if cfg.Listeners.Anthropic.WebSearchPort != 0 {
		t.Fatal("search must default to disabled")
	}
	cfg.Listeners.Anthropic.WebSearchPort = 80
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "web_search_port") {
		t.Fatal("privileged search port accepted", err)
	}
	cfg.Listeners.Anthropic.WebSearchPort = 8080
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestAnthropicSearchDependencyOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("listeners:\n  anthropic:\n    web_search_port: 9011\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"18888", "0", "80", "invalid", "65536"} {
		c, err := load(path, func(k string) (string, bool) { return v, k == "TOKENMANAGER_ANTHROPIC_WEB_SEARCH_PORT" })
		if v == "0" || v == "18888" {
			if err != nil || strconv.Itoa(int(c.Listeners.Anthropic.WebSearchPort)) != v {
				t.Fatalf("override %s: %v", v, err)
			}
		} else if err == nil {
			t.Fatalf("bad port accepted: %s", v)
		}
	}
}
