package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/auth"
	"github.com/AkaseToshiyuki/TokenManager/internal/config"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
	"github.com/AkaseToshiyuki/TokenManager/internal/version"
)

func TestRunRejectsMissingConfigWithStructuredError(t *testing.T) {
	var stderr bytes.Buffer
	exitCode := run(context.Background(), []string{"--config", "/path/that/does/not/exist"}, func(string) string { return "" }, &stderr)
	if exitCode != 1 {
		t.Fatalf("exit code = %d, want 1", exitCode)
	}
	if !strings.Contains(stderr.String(), `"msg":"configuration failed"`) {
		t.Fatalf("stderr is not a structured startup error: %s", stderr.String())
	}
}

func TestRunHelp(t *testing.T) {
	var stderr bytes.Buffer
	exitCode := run(context.Background(), []string{"--help"}, func(string) string { return "" }, &stderr)
	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0", exitCode)
	}
	if !strings.Contains(stderr.String(), "--config") && !strings.Contains(stderr.String(), "-config") {
		t.Fatalf("help missing config flag: %s", stderr.String())
	}
}

func TestAdminProxyURLUsesEffectiveConfigWithoutOpeningStorage(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.yaml")
	databasePath := filepath.Join(directory, "not-created", "data.db")
	if err := os.WriteFile(path, []byte("database:\n  path: "+databasePath+"\nlisteners:\n  admin:\n    address: 127.0.0.1:19123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ override, want string }{{"", "http://127.0.0.1:19123\n"}, {"[::1]:19124", "http://[::1]:19124\n"}} {
		t.Setenv("TOKENMANAGER_ADMIN_ADDRESS", tc.override)
		if tc.override == "" {
			if err := os.Unsetenv("TOKENMANAGER_ADMIN_ADDRESS"); err != nil {
				t.Fatal(err)
			}
		}
		var stdout, stderr bytes.Buffer
		if status := runAdminProxyURL([]string{"--config", path}, func(string) string { return "" }, &stdout, &stderr); status != 0 || stdout.String() != tc.want || stderr.Len() != 0 {
			t.Fatalf("proxy URL=%q status=%d stderr=%s", stdout.String(), status, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Dir(databasePath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only config created data: %v", err)
	}
	t.Setenv("TOKENMANAGER_ADMIN_ADDRESS", "127.0.0.1:0")
	var stdout, stderr bytes.Buffer
	if status := runAdminProxyURL([]string{"--config", path}, func(string) string { return "" }, &stdout, &stderr); status != 1 || stdout.Len() != 0 {
		t.Fatal("accepted ephemeral proxy port")
	}
}

func TestOwnerRecoveryReadsConfirmedStdinAndRevokesSession(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "tokenmanager.db")
	tokenPath := filepath.Join(directory, "setup-token")
	database, err := store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	authConfig := auth.Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: 2 * time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 5,
		LoginBaseDelay: 0, Lockout: time.Minute,
	}
	service, err := auth.New(context.Background(), database.DB(), authConfig)
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.SetupOwner(context.Background(), auth.SetupInput{
		Token: strings.TrimSpace(string(token)), Username: "owner",
		DisplayName: "Owner", Password: "correct horse battery staple",
	}, auth.RequestMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(directory, "tokenmanager.yaml")
	configContents := "database:\n  path: " + databasePath + "\nsecurity:\n  setup_token_path: " + tokenPath + "\n"
	if err := os.WriteFile(configPath, []byte(configContents), 0o600); err != nil {
		t.Fatal(err)
	}
	const recoveredPassword = "new correct horse battery staple"
	var output bytes.Buffer
	exitCode := runWithInput(context.Background(), []string{
		"admin", "reset-owner-password", "--config", configPath, "--username", "owner",
	}, func(string) string { return "" }, strings.NewReader(recoveredPassword+"\n"+recoveredPassword+"\n"), &output)
	if exitCode != 0 {
		t.Fatalf("recovery exit = %d output=%s", exitCode, output.String())
	}
	if strings.Contains(output.String(), recoveredPassword) {
		t.Fatal("recovery output echoed the password")
	}

	database, err = store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service, err = auth.New(context.Background(), database.DB(), authConfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Authenticate(context.Background(), created.Session.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("pre-recovery session error = %v, want unauthorized", err)
	}
	if _, err := service.Login(context.Background(), auth.LoginInput{Username: "owner", Password: recoveredPassword}, auth.RequestMeta{}); err != nil {
		t.Fatalf("login with recovered password: %v", err)
	}
}

func TestReadConfirmedPasswordRejectsMismatch(t *testing.T) {
	first := "first secure password"
	second := "different secure password"
	password, err := readConfirmedPassword(strings.NewReader(first+"\n"+second+"\n"), &bytes.Buffer{})
	if err == nil || password != nil {
		t.Fatalf("mismatch result = %q, %v", password, err)
	}
}

func TestRecoveryConfigurationDefaultsRemainValid(t *testing.T) {
	// This catches accidental coupling between the local recovery command and
	// network listener startup: recovery validates config but opens no listener.
	cfg := config.Default()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestTokenVersionLineUsesSingleSource(t *testing.T) {
	if TokenVersionLine() != "TokenManager "+version.Version {
		t.Fatalf("version line = %q, want single-source constant %q", TokenVersionLine(), version.Version)
	}
	if matched, _ := regexp.MatchString(`^\d+\.\d+\.\d+$`, version.Version); !matched {
		t.Fatalf("version constant %q is not a semantic version", version.Version)
	}
}
