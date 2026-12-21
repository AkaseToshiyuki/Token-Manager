// Package config loads and validates TokenManager's static process
// configuration. Business configuration belongs in the database instead.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxConfigBytes = 1 << 20

// Config is the complete static configuration for one TokenManager process.
type Config struct {
	Database  DatabaseConfig  `yaml:"database"`
	Listeners ListenersConfig `yaml:"listeners"`
	Server    ServerConfig    `yaml:"server"`
	Security  SecurityConfig  `yaml:"security"`
	Upstream  UpstreamConfig  `yaml:"upstream"`
	Logging   LoggingConfig   `yaml:"logging"`
}

// DatabaseConfig controls the local SQLite database.
type DatabaseConfig struct {
	Path string `yaml:"path"`
}

// ListenersConfig contains the three independently configurable security
// domains exposed by TokenManager.
type ListenersConfig struct {
	Admin     ListenerConfig          `yaml:"admin"`
	OpenAI    ListenerConfig          `yaml:"openai"`
	Anthropic AnthropicListenerConfig `yaml:"anthropic"`
}

// ListenerConfig controls one TCP HTTP listener.
type ListenerConfig struct {
	Enabled bool   `yaml:"enabled"`
	Address string `yaml:"address"`
}

type AnthropicListenerConfig struct {
	ListenerConfig `yaml:",inline"`
	WebSearchPort  uint16                `yaml:"web_search_port"`
	ModelAliases   []AnthropicModelAlias `yaml:"model_aliases"`
}

type AnthropicModelAlias struct {
	ID    string `yaml:"id"`
	Model string `yaml:"model"`
}

// The @ delimiter cannot occur in a real logical model name.
var (
	aliasID     = regexp.MustCompile(`^claude-compat@[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	aliasTarget = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]*$`)
)

func (c AnthropicListenerConfig) validateAliases() error {
	ids, models := make(map[string]bool), make(map[string]bool)
	for i, a := range c.ModelAliases {
		if len(a.ID) > 128 || !aliasID.MatchString(a.ID) || len(a.Model) > 128 || !aliasTarget.MatchString(a.Model) || strings.Contains(a.Model, "..") {
			return fmt.Errorf("listeners.anthropic.model_aliases[%d]: expected claude-compat@<slug> and a logical model name", i)
		}
		if ids[a.ID] || models[a.Model] {
			return fmt.Errorf("listeners.anthropic.model_aliases[%d]: duplicate id or model", i)
		}
		ids[a.ID], models[a.Model] = true, true
	}
	return nil
}

// ServerConfig contains HTTP lifecycle limits shared by all listeners.
type ServerConfig struct {
	ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
	ReadTimeout       time.Duration `yaml:"read_timeout"`
	WriteIdleTimeout  time.Duration `yaml:"write_idle_timeout"`
	IdleTimeout       time.Duration `yaml:"idle_timeout"`
	ShutdownTimeout   time.Duration `yaml:"shutdown_timeout"`
	MaxHeaderBytes    int           `yaml:"max_header_bytes"`
}

// SecurityConfig controls local authentication and at-rest secret protection.
// Empty setup-token and master-key paths place those files beside a file-backed
// database. In-memory databases require both paths to be explicit.
type SecurityConfig struct {
	SetupTokenPath      string        `yaml:"setup_token_path"`
	MasterKeyPath       string        `yaml:"master_key_path"`
	SessionCookieSecure bool          `yaml:"session_cookie_secure"`
	SessionAbsoluteTTL  time.Duration `yaml:"session_absolute_ttl"`
	SessionIdleTTL      time.Duration `yaml:"session_idle_ttl"`
	LoginMaxFailures    int           `yaml:"login_max_failures"`
	LoginBaseDelay      time.Duration `yaml:"login_base_delay"`
	LoginLockout        time.Duration `yaml:"login_lockout"`
	MaxJSONBodyBytes    int64         `yaml:"max_json_body_bytes"`
}

// UpstreamConfig contains process-wide outbound policy. It is deliberately
// static: Backend records cannot expand the SSRF allowlist.
type UpstreamConfig struct {
	MetricsBackendIDs      []string `yaml:"metrics_backend_ids"`
	AdditionalAllowedCIDRs []string `yaml:"additional_allowed_cidrs"`
}

// LoggingConfig controls the process-wide structured logger.
type LoggingConfig struct {
	Level string `yaml:"level"`
}

// Default returns a safe local administration configuration and the planned
// public inference listener defaults.
func Default() Config {
	return Config{
		Database: DatabaseConfig{Path: "./data/tokenmanager.db"},
		Listeners: ListenersConfig{
			Admin:  ListenerConfig{Enabled: true, Address: "127.0.0.1:9090"},
			OpenAI: ListenerConfig{Enabled: true, Address: "127.0.0.1:9091"},
			Anthropic: AnthropicListenerConfig{
				ListenerConfig: ListenerConfig{Enabled: true, Address: "127.0.0.1:9092"},
				ModelAliases:   []AnthropicModelAlias{{ID: "claude-compat@xulab-flash", Model: "DeepSeek-Flash"}},
			},
		},
		Server: ServerConfig{
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteIdleTimeout:  30 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ShutdownTimeout:   15 * time.Second,
			MaxHeaderBytes:    1 << 20,
		},
		Security: SecurityConfig{
			SessionAbsoluteTTL: 12 * time.Hour,
			SessionIdleTTL:     30 * time.Minute,
			LoginMaxFailures:   5,
			LoginBaseDelay:     100 * time.Millisecond,
			LoginLockout:       15 * time.Minute,
			MaxJSONBodyBytes:   64 << 10,
		},
		Logging: LoggingConfig{Level: "info"},
	}
}

// Load loads an optional strict YAML file over the defaults, applies supported
// TOKENMANAGER_* environment overrides, and validates the result. An empty
// path intentionally means "use defaults".
func Load(path string) (Config, error) {
	return load(path, os.LookupEnv)
}

type envLookup func(string) (string, bool)

func load(path string, lookup envLookup) (Config, error) {
	cfg := Default()

	if path != "" {
		contents, err := readConfig(path)
		if err != nil {
			return Config{}, err
		}

		decoder := yaml.NewDecoder(bytes.NewReader(contents))
		decoder.KnownFields(true)
		if err := decoder.Decode(&cfg); err != nil {
			return Config{}, fmt.Errorf("decode config %q: %w", path, err)
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			if err == nil {
				err = errors.New("multiple YAML documents are not supported")
			}
			return Config{}, fmt.Errorf("decode config %q: %w", path, err)
		}
	}

	if err := applyEnvironment(&cfg, lookup); err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

func readConfig(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config %q: %w", path, err)
	}
	defer file.Close()

	contents, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	if len(contents) > maxConfigBytes {
		return nil, fmt.Errorf("read config %q: file exceeds %d bytes", path, maxConfigBytes)
	}
	return contents, nil
}

func applyEnvironment(cfg *Config, lookup envLookup) error {
	stringOverrides := []struct {
		name   string
		target *string
	}{
		{"TOKENMANAGER_DATABASE_PATH", &cfg.Database.Path},
		{"TOKENMANAGER_ADMIN_ADDRESS", &cfg.Listeners.Admin.Address},
		{"TOKENMANAGER_OPENAI_ADDRESS", &cfg.Listeners.OpenAI.Address},
		{"TOKENMANAGER_ANTHROPIC_ADDRESS", &cfg.Listeners.Anthropic.Address},
		{"TOKENMANAGER_LOG_LEVEL", &cfg.Logging.Level},
		{"TOKENMANAGER_SETUP_TOKEN_PATH", &cfg.Security.SetupTokenPath},
		{"TOKENMANAGER_MASTER_KEY_PATH", &cfg.Security.MasterKeyPath},
	}
	for _, override := range stringOverrides {
		if value, ok := lookup(override.name); ok {
			*override.target = value
		}
	}

	const searchPort = "TOKENMANAGER_ANTHROPIC_WEB_SEARCH_PORT"
	if value, ok := lookup(searchPort); ok {
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil {
			return fmt.Errorf("parse %s: expected a port number", searchPort)
		}
		cfg.Listeners.Anthropic.WebSearchPort = uint16(port)
	}
	boolOverrides := []struct {
		name   string
		target *bool
	}{
		{"TOKENMANAGER_ADMIN_ENABLED", &cfg.Listeners.Admin.Enabled},
		{"TOKENMANAGER_OPENAI_ENABLED", &cfg.Listeners.OpenAI.Enabled},
		{"TOKENMANAGER_ANTHROPIC_ENABLED", &cfg.Listeners.Anthropic.Enabled},
		{"TOKENMANAGER_SESSION_COOKIE_SECURE", &cfg.Security.SessionCookieSecure},
	}
	for _, override := range boolOverrides {
		value, ok := lookup(override.name)
		if !ok {
			continue
		}
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("parse %s: %w", override.name, err)
		}
		*override.target = parsed
	}

	durationOverrides := []struct {
		name   string
		target *time.Duration
	}{
		{"TOKENMANAGER_READ_HEADER_TIMEOUT", &cfg.Server.ReadHeaderTimeout},
		{"TOKENMANAGER_READ_TIMEOUT", &cfg.Server.ReadTimeout},
		{"TOKENMANAGER_WRITE_IDLE_TIMEOUT", &cfg.Server.WriteIdleTimeout},
		{"TOKENMANAGER_IDLE_TIMEOUT", &cfg.Server.IdleTimeout},
		{"TOKENMANAGER_SHUTDOWN_TIMEOUT", &cfg.Server.ShutdownTimeout},
		{"TOKENMANAGER_SESSION_ABSOLUTE_TTL", &cfg.Security.SessionAbsoluteTTL},
		{"TOKENMANAGER_SESSION_IDLE_TTL", &cfg.Security.SessionIdleTTL},
		{"TOKENMANAGER_LOGIN_BASE_DELAY", &cfg.Security.LoginBaseDelay},
		{"TOKENMANAGER_LOGIN_LOCKOUT", &cfg.Security.LoginLockout},
	}
	for _, override := range durationOverrides {
		value, ok := lookup(override.name)
		if !ok {
			continue
		}
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("parse %s: %w", override.name, err)
		}
		*override.target = parsed
	}

	if value, ok := lookup("TOKENMANAGER_MAX_HEADER_BYTES"); ok {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("parse TOKENMANAGER_MAX_HEADER_BYTES: %w", err)
		}
		cfg.Server.MaxHeaderBytes = parsed
	}
	if value, ok := lookup("TOKENMANAGER_LOGIN_MAX_FAILURES"); ok {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("parse TOKENMANAGER_LOGIN_MAX_FAILURES: %w", err)
		}
		cfg.Security.LoginMaxFailures = parsed
	}
	if value, ok := lookup("TOKENMANAGER_MAX_JSON_BODY_BYTES"); ok {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("parse TOKENMANAGER_MAX_JSON_BODY_BYTES: %w", err)
		}
		cfg.Security.MaxJSONBodyBytes = parsed
	}
	if value, ok := lookup("TOKENMANAGER_ADDITIONAL_ALLOWED_CIDRS"); ok {
		if value == "" {
			cfg.Upstream.AdditionalAllowedCIDRs = nil
		} else {
			cfg.Upstream.AdditionalAllowedCIDRs = strings.Split(value, ",")
		}
	}
	return nil
}

// Validate rejects configuration that would otherwise fail ambiguously during
// startup.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Database.Path) == "" {
		return errors.New("database.path must not be empty")
	}
	if c.Server.ReadHeaderTimeout <= 0 {
		return errors.New("server.read_header_timeout must be positive")
	}
	if c.Server.ReadTimeout <= 0 {
		return errors.New("server.read_timeout must be positive")
	}
	if c.Server.WriteIdleTimeout <= 0 {
		return errors.New("server.write_idle_timeout must be positive")
	}
	if c.Server.IdleTimeout <= 0 {
		return errors.New("server.idle_timeout must be positive")
	}
	if c.Server.ShutdownTimeout <= 0 {
		return errors.New("server.shutdown_timeout must be positive")
	}
	if c.Server.MaxHeaderBytes <= 0 {
		return errors.New("server.max_header_bytes must be positive")
	}
	if c.Security.SessionAbsoluteTTL <= 0 {
		return errors.New("security.session_absolute_ttl must be positive")
	}
	if c.Security.SessionIdleTTL <= 0 || c.Security.SessionIdleTTL > c.Security.SessionAbsoluteTTL {
		return errors.New("security.session_idle_ttl must be positive and no greater than session_absolute_ttl")
	}
	if c.Security.LoginMaxFailures < 2 || c.Security.LoginMaxFailures > 100 {
		return errors.New("security.login_max_failures must be between 2 and 100")
	}
	if c.Security.LoginBaseDelay < 0 || c.Security.LoginBaseDelay > 10*time.Second {
		return errors.New("security.login_base_delay must be between zero and 10 seconds")
	}
	if c.Security.LoginLockout <= 0 {
		return errors.New("security.login_lockout must be positive")
	}
	if c.Security.MaxJSONBodyBytes < 1024 || c.Security.MaxJSONBodyBytes > 1<<20 {
		return errors.New("security.max_json_body_bytes must be between 1024 and 1048576")
	}
	if c.Security.SetupTokenPath != strings.TrimSpace(c.Security.SetupTokenPath) {
		return errors.New("security.setup_token_path must not contain surrounding whitespace")
	}
	if c.Security.MasterKeyPath != strings.TrimSpace(c.Security.MasterKeyPath) {
		return errors.New("security.master_key_path must not contain surrounding whitespace")
	}
	if c.Database.Path == ":memory:" && c.Security.MasterKeyPath == "" {
		return errors.New("security.master_key_path is required for an in-memory database")
	}
	if c.Database.Path == ":memory:" && c.Security.SetupTokenPath == "" {
		return errors.New("security.setup_token_path is required for an in-memory database")
	}
	if err := validateSecurityPaths(c.Database.Path, c.Security.SetupTokenPath, c.Security.MasterKeyPath); err != nil {
		return err
	}
	if _, err := c.AdditionalAllowedPrefixes(); err != nil {
		return err
	}

	switch strings.ToLower(c.Logging.Level) {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("logging.level %q must be debug, info, warn, or error", c.Logging.Level)
	}

	if port := c.Listeners.Anthropic.WebSearchPort; port > 0 && port < 1024 {
		return errors.New("listeners.anthropic.web_search_port: expected 0 or 1024–65535")
	}
	if err := c.Listeners.Anthropic.validateAliases(); err != nil {
		return err
	}
	listeners := []struct {
		name string
		cfg  ListenerConfig
	}{
		{"admin", c.Listeners.Admin},
		{"openai", c.Listeners.OpenAI},
		{"anthropic", c.Listeners.Anthropic.ListenerConfig},
	}
	enabled := 0
	addresses := make(map[string]string, len(listeners))
	for _, listener := range listeners {
		if !listener.cfg.Enabled {
			continue
		}
		enabled++
		if err := validateAddress(listener.cfg.Address); err != nil {
			return fmt.Errorf("listeners.%s.address: %w", listener.name, err)
		}
		_, port, _ := net.SplitHostPort(listener.cfg.Address)
		if previous, ok := addresses[listener.cfg.Address]; ok && port != "0" && (previous == "admin" || listener.name == "admin") {
			return fmt.Errorf("listeners.%s.address duplicates enabled listener %s", listener.name, previous)
		}
		addresses[listener.cfg.Address] = listener.name
	}
	if enabled == 0 {
		return errors.New("at least one listener must be enabled")
	}
	if c.Listeners.Admin.Enabled && !loopbackListener(c.Listeners.Admin.Address) {
		return errors.New("listeners.admin.address must use a loopback host in stage 1")
	}
	return nil
}

// AdditionalAllowedPrefixes parses the static outbound allowlist into the
// representation consumed by upstreamhttp. Requiring canonical CIDR strings
// keeps reviews and configuration diffs unambiguous.
func (c Config) AdditionalAllowedPrefixes() ([]netip.Prefix, error) {
	const maximumAdditionalCIDRs = 128
	values := c.Upstream.AdditionalAllowedCIDRs
	if len(values) > maximumAdditionalCIDRs {
		return nil, fmt.Errorf("upstream.additional_allowed_cidrs must contain at most %d entries", maximumAdditionalCIDRs)
	}
	prefixes := make([]netip.Prefix, 0, len(values))
	seen := make(map[netip.Prefix]struct{}, len(values))
	for index, value := range values {
		if value == "" || value != strings.TrimSpace(value) {
			return nil, fmt.Errorf("upstream.additional_allowed_cidrs[%d] must be a non-empty canonical CIDR without surrounding whitespace", index)
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil || !prefix.IsValid() || prefix.Addr().Is4In6() || prefix != prefix.Masked() || value != prefix.String() {
			return nil, fmt.Errorf("upstream.additional_allowed_cidrs[%d] must be a canonical IPv4 or IPv6 CIDR", index)
		}
		if _, duplicate := seen[prefix]; duplicate {
			return nil, fmt.Errorf("upstream.additional_allowed_cidrs[%d] duplicates an earlier entry", index)
		}
		seen[prefix] = struct{}{}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func validateSecurityPaths(databasePath, setupTokenPath, masterKeyPath string) error {
	if databasePath == ":memory:" {
		if setupTokenPath == "" || masterKeyPath == "" {
			return nil
		}
		return requireDifferentPaths("security.master_key_path", masterKeyPath, "security.setup_token_path", setupTokenPath)
	}

	databaseAbsolute, err := filepath.Abs(databasePath)
	if err != nil {
		return fmt.Errorf("resolve database.path: %w", err)
	}
	directory := filepath.Dir(databaseAbsolute)
	if setupTokenPath == "" {
		setupTokenPath = filepath.Join(directory, "setup-token")
	}
	if masterKeyPath == "" {
		masterKeyPath = filepath.Join(directory, "master-key")
	}
	if err := requireDifferentPaths("security.setup_token_path", setupTokenPath, "database.path", databaseAbsolute); err != nil {
		return err
	}
	if err := requireDifferentPaths("security.master_key_path", masterKeyPath, "database.path", databaseAbsolute); err != nil {
		return err
	}
	return requireDifferentPaths("security.master_key_path", masterKeyPath, "security.setup_token_path", setupTokenPath)
}

func requireDifferentPaths(leftName, leftPath, rightName, rightPath string) error {
	leftAbsolute, err := filepath.Abs(leftPath)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", leftName, err)
	}
	rightAbsolute, err := filepath.Abs(rightPath)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", rightName, err)
	}
	if filepath.Clean(leftAbsolute) == filepath.Clean(rightAbsolute) {
		return fmt.Errorf("%s must differ from %s", leftName, rightName)
	}
	return nil
}

func loopbackListener(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateAddress(address string) error {
	if address != strings.TrimSpace(address) || address == "" {
		return errors.New("must be a non-empty host:port without surrounding whitespace")
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("must be host:port: %w", err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return fmt.Errorf("port %q must be between 0 and 65535", port)
	}
	return nil
}

func (c Config) SharedInferenceAddress() bool {
	a, b := c.Listeners.OpenAI, c.Listeners.Anthropic
	_, port, err := net.SplitHostPort(a.Address)
	return err == nil && port != "0" && a.Enabled && b.Enabled && a.Address == b.Address
}
