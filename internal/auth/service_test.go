package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

const (
	testOwnerPassword = "correct horse battery staple"
	testNewPassword   = "new correct horse battery staple"
)

func TestSetupCredentialIsRestrictedAndOnlyDigestIsStored(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()

	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("setup token mode = %04o, want 0600", got)
	}
	token := readTestToken(t, tokenPath)
	var digest []byte
	if err := database.DB().QueryRow("SELECT token_digest FROM setup_credentials WHERE singleton = 1").Scan(&digest); err != nil {
		t.Fatal(err)
	}
	if len(digest) != 32 {
		t.Fatalf("digest length = %d, want 32", len(digest))
	}
	if strings.Contains(string(digest), token) {
		t.Fatal("database stored the plaintext setup token")
	}
	required, err := service.SetupStatus(context.Background())
	if err != nil || !required {
		t.Fatalf("SetupStatus = %v, %v; want required", required, err)
	}
}

func TestConcurrentSetupCreatesExactlyOneOwnerAndSession(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	token := readTestToken(t, tokenPath)

	const contenders = 20
	start := make(chan struct{})
	results := make(chan error, contenders)
	var wait sync.WaitGroup
	for index := 0; index < contenders; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := service.SetupOwner(context.Background(), SetupInput{
				Token: token, Username: "owner", DisplayName: "Primary Owner", Password: testOwnerPassword,
			}, RequestMeta{RequestID: "concurrent-test"})
			results <- err
		}()
	}
	close(start)
	wait.Wait()
	close(results)

	successes := 0
	for err := range results {
		if err == nil {
			successes++
			continue
		}
		if !errors.Is(err, ErrSetupComplete) {
			t.Fatalf("losing setup returned %v, want ErrSetupComplete", err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful setup count = %d, want 1", successes)
	}
	for query, want := range map[string]int{
		"SELECT COUNT(*) FROM admin_users WHERE role = 'owner'":                                    1,
		"SELECT COUNT(*) FROM admin_sessions WHERE revoked_at IS NULL":                             1,
		"SELECT COUNT(*) FROM audit_logs WHERE event_type = 'admin.setup' AND outcome = 'success'": 1,
		"SELECT COUNT(*) FROM setup_credentials":                                                   0,
	} {
		var got int
		if err := database.DB().QueryRow(query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s = %d, want %d", query, got, want)
		}
	}
	if _, err := os.Stat(tokenPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("consumed setup token still exists: %v", err)
	}
	required, err := service.SetupStatus(context.Background())
	if err != nil || required {
		t.Fatalf("SetupStatus after setup = %v, %v; want active", required, err)
	}
}

func TestConcurrentSetupAcrossIndependentServicesCreatesOneOwner(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "tokenmanager.db")
	tokenPath := filepath.Join(directory, "setup-token")
	firstStore, err := store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer firstStore.Close()
	first, err := New(context.Background(), firstStore.DB(), testAuthConfig(tokenPath))
	if err != nil {
		t.Fatal(err)
	}
	secondStore, err := store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer secondStore.Close()
	second, err := New(context.Background(), secondStore.DB(), testAuthConfig(tokenPath))
	if err != nil {
		t.Fatal(err)
	}
	token := readTestToken(t, tokenPath)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, service := range []*Service{first, second} {
		go func(candidate *Service) {
			<-start
			_, err := candidate.SetupOwner(context.Background(), SetupInput{
				Token: token, Username: "owner", DisplayName: "Owner", Password: testOwnerPassword,
			}, RequestMeta{})
			results <- err
		}(service)
	}
	close(start)
	successes := 0
	for range 2 {
		err := <-results
		if err == nil {
			successes++
		} else if !errors.Is(err, ErrSetupComplete) {
			t.Fatalf("concurrent independent setup error = %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("independent service setup successes = %d, want 1", successes)
	}
	var owners int
	if err := firstStore.DB().QueryRow("SELECT COUNT(*) FROM admin_users WHERE role = 'owner'").Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Fatalf("Owner count = %d, want 1", owners)
	}
}

func TestLoginBackoffLockoutAndRecoveryAfterDeadline(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	service.config.LoginMaxFails = 3
	service.config.LoginBaseDelay = time.Millisecond
	var slept []time.Duration
	service.wait = func(_ context.Context, delay time.Duration) error {
		slept = append(slept, delay)
		return nil
	}
	base := time.Unix(1_700_000_000, 0)
	service.now = func() time.Time { return base }
	created := setupTestOwner(t, service, tokenPath)
	subject := knownLoginSubject(created.User.ID)

	for attempt := 1; attempt <= 2; attempt++ {
		_, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: "wrong-password-value"}, RequestMeta{})
		if !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("attempt %d error = %v, want invalid credentials", attempt, err)
		}
	}
	if len(slept) != 2 || slept[0] != time.Millisecond || slept[1] != 2*time.Millisecond {
		t.Fatalf("backoff delays = %v, want [1ms 2ms]", slept)
	}
	_, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: "wrong-password-value"}, RequestMeta{})
	var locked *LockedError
	if !errors.As(err, &locked) || locked.RetryAfter != service.config.Lockout {
		t.Fatalf("threshold error = %#v, want lockout", err)
	}
	var originalDeadline int64
	if err := database.DB().QueryRow("SELECT locked_until FROM admin_login_attempts WHERE subject_digest = ?", subject[:]).Scan(&originalDeadline); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		_, err = service.Login(context.Background(), LoginInput{Username: "owner", Password: testOwnerPassword}, RequestMeta{})
		if !errors.As(err, &locked) {
			t.Fatalf("correct password during lock error = %v, want lockout", err)
		}
	}
	var unchangedDeadline int64
	if err := database.DB().QueryRow("SELECT locked_until FROM admin_login_attempts WHERE subject_digest = ?", subject[:]).Scan(&unchangedDeadline); err != nil {
		t.Fatal(err)
	}
	if unchangedDeadline != originalDeadline {
		t.Fatalf("locked deadline changed from %d to %d", originalDeadline, unchangedDeadline)
	}
	var lockTransitions int
	if err := database.DB().QueryRow(`
SELECT COUNT(*) FROM audit_logs
WHERE event_type = 'admin.login' AND outcome = 'denied' AND details_json LIKE '%"reason":"locked"%'`).Scan(&lockTransitions); err != nil {
		t.Fatal(err)
	}
	if lockTransitions != 1 {
		t.Fatalf("lock transition audit count = %d, want 1", lockTransitions)
	}
	base = base.Add(service.config.Lockout + time.Millisecond)
	if _, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: "wrong-password-value"}, RequestMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("first failure after lock expiry = %v, want invalid credentials", err)
	}
	var resetAttempts int
	var resetDeadline int64
	if err := database.DB().QueryRow("SELECT failed_attempts, locked_until FROM admin_login_attempts WHERE subject_digest = ?", subject[:]).Scan(&resetAttempts, &resetDeadline); err != nil {
		t.Fatal(err)
	}
	if resetAttempts != 1 || resetDeadline != 0 {
		t.Fatalf("post-expiry state = attempts %d deadline %d, want 1/0", resetAttempts, resetDeadline)
	}
	if _, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: testOwnerPassword}, RequestMeta{}); err != nil {
		t.Fatalf("login after lockout deadline: %v", err)
	}
}

func TestUnknownAndInvalidUsernamesShareOneFailureBucket(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	setupTestOwner(t, service, tokenPath)
	service.config.LoginMaxFails = 2

	for index := range 100 {
		username := fmt.Sprintf("unknown-%d", index)
		_, err := service.Login(context.Background(), LoginInput{Username: username, Password: "wrong-password-value"}, RequestMeta{})
		if index == 0 && !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("first unknown login error = %v", err)
		}
		if index > 0 {
			var locked *LockedError
			if !errors.As(err, &locked) {
				t.Fatalf("unknown login %d error = %v, want shared lock", index, err)
			}
		}
	}
	_, _ = service.Login(context.Background(), LoginInput{Username: "not valid spaces", Password: "wrong-password-value"}, RequestMeta{})
	var rows int
	if err := database.DB().QueryRow("SELECT COUNT(*) FROM admin_login_attempts").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("login attempt rows = %d, want one fixed unknown bucket", rows)
	}
	var audits int
	if err := database.DB().QueryRow("SELECT COUNT(*) FROM audit_logs WHERE event_type = 'admin.login'").Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Fatalf("unknown login audit count = %d, want only failure and lock transition", audits)
	}
}

func TestArgonVerifierShedsWorkWhenSlotsAreFull(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	setupTestOwner(t, service, tokenPath)
	argonWork <- struct{}{}
	argonWork <- struct{}{}
	defer func() {
		<-argonWork
		<-argonWork
	}()
	_, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: testOwnerPassword}, RequestMeta{})
	if !errors.Is(err, ErrAuthenticationBusy) {
		t.Fatalf("Login error = %v, want ErrAuthenticationBusy", err)
	}
	var failures int
	if err := database.DB().QueryRow("SELECT COUNT(*) FROM admin_login_attempts").Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if failures != 0 {
		t.Fatalf("busy verifier recorded %d credential failures", failures)
	}
}

func TestBackoffWaitHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	started := time.Now()
	if err := waitForDelay(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitForDelay error = %v, want context cancellation", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("canceled backoff waited instead of returning")
	}
}

func TestSessionIdleAndAbsoluteExpiry(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	base := time.Unix(1_700_000_000, 0)
	service.now = func() time.Time { return base }
	created := setupTestOwner(t, service, tokenPath)

	base = base.Add(service.config.SessionIdleTTL + time.Millisecond)
	if _, err := service.Authenticate(context.Background(), created.Session.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("idle-expired session error = %v, want unauthorized", err)
	}

	base = time.Unix(1_700_000_000, 0).Add(service.config.SessionAbsoluteTTL - time.Minute)
	digest, _ := decodeAndDigestToken(created.Session.Token)
	if _, err := database.DB().Exec("UPDATE admin_sessions SET last_seen_at = ? WHERE token_digest = ?", base.UnixMilli(), digest[:]); err != nil {
		t.Fatal(err)
	}
	base = time.Unix(1_700_000_000, 0).Add(service.config.SessionAbsoluteTTL + time.Millisecond)
	if _, err := service.Authenticate(context.Background(), created.Session.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("absolute-expired session error = %v, want unauthorized", err)
	}
}

func TestRecoveryResetsPasswordRevokesSessionsAndKeepsSetupClosed(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	first := setupTestOwner(t, service, tokenPath)
	second, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: testOwnerPassword}, RequestMeta{})
	if err != nil {
		t.Fatal(err)
	}
	service.config.LoginMaxFails = 2
	for range 2 {
		_, _ = service.Login(context.Background(), LoginInput{Username: "owner", Password: "wrong-password-value"}, RequestMeta{})
	}
	if err := service.ResetOwnerPassword(context.Background(), "owner", testNewPassword); err != nil {
		t.Fatalf("ResetOwnerPassword: %v", err)
	}
	for _, token := range []string{first.Session.Token, second.Session.Token} {
		if _, err := service.Authenticate(context.Background(), token); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("old session remained usable: %v", err)
		}
	}
	if _, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: testOwnerPassword}, RequestMeta{}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password login = %v, want invalid credentials", err)
	}
	if _, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: testNewPassword}, RequestMeta{}); err != nil {
		t.Fatalf("new password login: %v", err)
	}
	required, err := service.SetupStatus(context.Background())
	if err != nil || required {
		t.Fatalf("recovery reopened setup: required=%v err=%v", required, err)
	}
	if _, err := os.Stat(tokenPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery recreated setup token: %v", err)
	}
}

func TestRecoveryRejectsInFlightLoginAcrossIndependentStores(t *testing.T) {
	for _, replacement := range []string{testNewPassword, testOwnerPassword} {
		t.Run(fmt.Sprintf("same-password=%v", replacement == testOwnerPassword), func(t *testing.T) {
			service, database, tokenPath := newTestService(t)
			defer database.Close()
			original := setupTestOwner(t, service, tokenPath)
			secondStore, err := store.Open(context.Background(), database.Path())
			if err != nil {
				t.Fatal(err)
			}
			defer secondStore.Close()
			recovery, err := New(context.Background(), secondStore.DB(), testAuthConfig(tokenPath))
			if err != nil {
				t.Fatal(err)
			}
			// Identical timestamps rule out a timestamp-only credential check.
			base := time.Now().Truncate(time.Millisecond)
			recovery.now = func() time.Time { return base }
			verified, resume := make(chan struct{}), make(chan struct{})
			var pause, release sync.Once
			defer release.Do(func() { close(resume) })
			service.now = func() time.Time {
				pause.Do(func() { close(verified); <-resume })
				return base
			}
			finished := make(chan error, 1)
			go func() {
				_, err := service.Login(context.Background(), LoginInput{Username: "owner", Password: testOwnerPassword}, RequestMeta{})
				finished <- err
			}()
			select {
			case <-verified:
			case <-time.After(5 * time.Second):
				t.Fatal("login did not reach its post-verification barrier")
			}
			if err := recovery.ResetOwnerPassword(context.Background(), "owner", replacement); err != nil {
				t.Fatal(err)
			}
			release.Do(func() { close(resume) })
			select {
			case err := <-finished:
				if !errors.Is(err, ErrInvalidCredentials) {
					t.Fatalf("stale-password login = %v, want invalid credentials", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("login did not finish")
			}
			if _, err := recovery.Authenticate(context.Background(), original.Session.Token); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("old session = %v, want unauthorized", err)
			}
			var activeSessions, loginSuccesses int
			if err := secondStore.DB().QueryRow("SELECT COUNT(*) FROM admin_sessions WHERE revoked_at IS NULL").Scan(&activeSessions); err != nil {
				t.Fatal(err)
			}
			if err := secondStore.DB().QueryRow("SELECT COUNT(*) FROM audit_logs WHERE event_type = 'admin.login' AND outcome = 'success'").Scan(&loginSuccesses); err != nil {
				t.Fatal(err)
			}
			if activeSessions != 0 || loginSuccesses != 0 {
				t.Fatalf("stale verification created sessions=%d/success audits=%d", activeSessions, loginSuccesses)
			}
			if _, err := recovery.Login(context.Background(), LoginInput{Username: "owner", Password: replacement}, RequestMeta{}); err != nil {
				t.Fatalf("current-password login: %v", err)
			}
		})
	}
}

func TestDatabaseProtectsLastOwnerAndAppendOnlyRedactedAudit(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	created := setupTestOwner(t, service, tokenPath)
	if _, err := database.DB().Exec("DELETE FROM admin_users WHERE id = ?", created.User.ID); err == nil || !strings.Contains(err.Error(), "last active owner") {
		t.Fatalf("delete last Owner error = %v", err)
	}
	if _, err := database.DB().Exec("UPDATE admin_users SET role = 'admin' WHERE id = ?", created.User.ID); err == nil || !strings.Contains(err.Error(), "last active owner") {
		t.Fatalf("demote last Owner error = %v", err)
	}
	if err := appendAudit(context.Background(), database.DB(), time.Now().UnixMilli(), &created.User.ID, "test.redaction", "success", "test", "one", RequestMeta{}, map[string]any{
		"password": "plaintext-password", "nested": map[string]any{"api_key": "plaintext-key", "safe": "visible"},
	}); err != nil {
		t.Fatal(err)
	}
	var details string
	if err := database.DB().QueryRow("SELECT details_json FROM audit_logs WHERE event_type = 'test.redaction'").Scan(&details); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(details, "plaintext") || !strings.Contains(details, "[REDACTED]") || !strings.Contains(details, "visible") {
		t.Fatalf("unexpected redacted audit JSON: %s", details)
	}
	if _, err := database.DB().Exec("UPDATE audit_logs SET outcome = 'failure' WHERE event_type = 'test.redaction'"); err == nil {
		t.Fatal("audit UPDATE unexpectedly succeeded")
	}
	if _, err := database.DB().Exec("DELETE FROM audit_logs WHERE event_type = 'test.redaction'"); err == nil {
		t.Fatal("audit DELETE unexpectedly succeeded")
	}
}

func TestSetupCredentialMismatchAndUnsafeDirectoryFailClosed(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	defer database.Close()
	_ = service
	if err := os.Chmod(tokenPath, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), database.DB(), testAuthConfig(tokenPath)); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("insecure setup file error = %v", err)
	}
	if err := os.Chmod(tokenPath, 0o600); err != nil {
		t.Fatal(err)
	}
	replacement, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenPath, []byte(replacement+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), database.DB(), testAuthConfig(tokenPath)); err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("mismatched setup digest error = %v", err)
	}

	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretFile(filepath.Join(shared, "setup-token"), replacement); err == nil || !strings.Contains(err.Error(), "group and other") {
		t.Fatalf("unsafe parent error = %v", err)
	}
	info, err := os.Stat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("writeSecretFile changed shared directory mode to %04o", info.Mode().Perm())
	}
}

func TestActiveRestartDoesNotDeleteConfiguredSetupPath(t *testing.T) {
	service, database, tokenPath := newTestService(t)
	setupTestOwner(t, service, tokenPath)
	const sentinel = "operator-owned-sentinel\n"
	if err := os.WriteFile(tokenPath, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(context.Background(), filepath.Join(filepath.Dir(tokenPath), "tokenmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := New(context.Background(), reopened.DB(), testAuthConfig(tokenPath)); err != nil {
		t.Fatalf("restart active service: %v", err)
	}
	contents, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("active restart deleted sentinel: %v", err)
	}
	if string(contents) != sentinel {
		t.Fatalf("active restart changed sentinel to %q", contents)
	}
}

func newTestService(t *testing.T) (*Service, *store.Store, string) {
	t.Helper()
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "tokenmanager.db"))
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(directory, "setup-token")
	service, err := New(context.Background(), database.DB(), testAuthConfig(tokenPath))
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	return service, database, tokenPath
}

func testAuthConfig(tokenPath string) Config {
	return Config{
		SetupTokenPath: tokenPath, SessionAbsoluteTTL: 2 * time.Hour,
		SessionIdleTTL: 15 * time.Minute, LoginMaxFails: 5,
		LoginBaseDelay: 0, Lockout: time.Minute,
	}
}

func readTestToken(t *testing.T, path string) string {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(contents))
}

func setupTestOwner(t *testing.T, service *Service, tokenPath string) Authenticated {
	t.Helper()
	result, err := service.SetupOwner(context.Background(), SetupInput{
		Token: readTestToken(t, tokenPath), Username: "owner",
		DisplayName: "Primary Owner", Password: testOwnerPassword,
	}, RequestMeta{})
	if err != nil {
		t.Fatalf("SetupOwner: %v", err)
	}
	return result
}

func TestNumericPasswordMinimum(t *testing.T) {
	for password, valid := range map[string]bool{"13572468": true, "1357246": false, "一二三四五六七": false, "一二三四五六七八": true} {
		if (validatePassword(password) == nil) != valid {
			t.Fatalf("unexpected validation for %d runes", len([]rune(password)))
		}
	}
}
