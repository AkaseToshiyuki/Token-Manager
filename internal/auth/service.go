// Package auth implements the management plane's first-run Owner, password,
// session, CSRF, lockout, audit, and local recovery security boundary.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	secretBytes = 32
	ownerRole   = "owner"
)

var (
	ErrSetupComplete       = errors.New("setup is already complete")
	ErrInvalidSetupToken   = errors.New("invalid setup token")
	ErrInvalidCredentials  = errors.New("invalid credentials")
	ErrUnauthorized        = errors.New("authentication required")
	ErrInvalidCSRF         = errors.New("invalid CSRF token")
	ErrOwnerNotFound       = errors.New("active Owner was not found")
	ErrInvalidInput        = errors.New("invalid input")
	usernamePattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{2,63}$`)
	errSetupStateCorrupted = errors.New("setup state is inconsistent")
	unknownLoginSubject    = sha256.Sum256([]byte("tokenmanager:admin-login:unknown-or-invalid"))
)

// LockedError is returned after the configured failed-login threshold.
type LockedError struct {
	RetryAfter time.Duration
}

func (err *LockedError) Error() string { return "login temporarily locked" }

// Config contains only the static management authentication policy.
type Config struct {
	SetupTokenPath     string
	SessionAbsoluteTTL time.Duration
	SessionIdleTTL     time.Duration
	LoginMaxFails      int
	LoginBaseDelay     time.Duration
	Lockout            time.Duration
}

// RequestMeta contains bounded, non-secret request audit context.
type RequestMeta struct {
	RequestID  string
	RemoteAddr string
}

// User is the public administrator identity returned by management APIs.
type User struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

// Session contains newly generated browser credentials. Raw values are never
// persisted and callers must only place them in their respective cookies.
type Session struct {
	Token     string
	CSRFToken string
	ExpiresAt time.Time
}

// Authenticated is returned by setup and login.
type Authenticated struct {
	User    User
	Session Session
}

type SetupInput struct {
	Token       string
	Username    string
	DisplayName string
	Password    string
}

type LoginInput struct {
	Username string
	Password string
}

// Service owns management authentication persistence.
type Service struct {
	db     *sql.DB
	config Config
	now    func() time.Time
	wait   func(context.Context, time.Duration) error

	setupMu sync.Mutex
	dummy   string
}

// New validates the security policy and creates or recovers the first-run
// setup credential. The credential file contains the only plaintext copy.
func New(ctx context.Context, db *sql.DB, cfg Config) (*Service, error) {
	if db == nil {
		return nil, errors.New("auth database is required")
	}
	if strings.TrimSpace(cfg.SetupTokenPath) == "" {
		return nil, errors.New("setup token path is required")
	}
	if cfg.SessionAbsoluteTTL <= 0 {
		return nil, errors.New("session absolute TTL must be positive")
	}
	if cfg.SessionIdleTTL <= 0 || cfg.SessionIdleTTL > cfg.SessionAbsoluteTTL {
		return nil, errors.New("session idle TTL must be positive and no greater than the absolute TTL")
	}
	if cfg.LoginMaxFails < 2 || cfg.LoginMaxFails > 100 {
		return nil, errors.New("login max failures must be between 2 and 100")
	}
	if cfg.LoginBaseDelay < 0 || cfg.LoginBaseDelay > 10*time.Second {
		return nil, errors.New("login base delay must be between zero and 10 seconds")
	}
	if cfg.Lockout <= 0 {
		return nil, errors.New("login lockout must be positive")
	}
	dummy, err := hashPassword(base64.RawURLEncoding.EncodeToString(make([]byte, secretBytes)))
	if err != nil {
		return nil, fmt.Errorf("create dummy password verifier: %w", err)
	}
	service := &Service{
		db: db, config: cfg, now: time.Now, wait: waitForDelay, dummy: dummy,
	}
	if err := service.ensureSetupCredential(ctx); err != nil {
		return nil, err
	}
	return service, nil
}

// SetupStatus reports whether the permanent first-run transition occurred.
func (service *Service) SetupStatus(ctx context.Context) (bool, error) {
	active, err := setupActive(ctx, service.db)
	if err != nil {
		return false, err
	}
	return !active, nil
}

// SetupOwner atomically consumes the setup credential, creates the initial
// Owner and starts a browser session. Only one concurrent request can commit.
func (service *Service) SetupOwner(ctx context.Context, input SetupInput, meta RequestMeta) (Authenticated, error) {
	service.setupMu.Lock()
	defer service.setupMu.Unlock()
	active, err := setupActive(ctx, service.db)
	if err != nil {
		return Authenticated{}, err
	}
	if active {
		return Authenticated{}, ErrSetupComplete
	}

	username, displayName, err := validateIdentity(input.Username, input.DisplayName)
	if err != nil {
		return Authenticated{}, errors.Join(ErrInvalidInput, err)
	}
	if err := validatePassword(input.Password); err != nil {
		return Authenticated{}, errors.Join(ErrInvalidInput, err)
	}
	providedDigest, validTokenEncoding := decodeAndDigestToken(input.Token)
	if !validTokenEncoding {
		_ = appendAudit(ctx, service.db, service.now().UnixMilli(), nil, "admin.setup", "denied", "system", "bootstrap", meta, map[string]any{"reason": "invalid_token"})
		return Authenticated{}, ErrInvalidSetupToken
	}

	var expectedDigest []byte
	if err := service.db.QueryRowContext(ctx, "SELECT token_digest FROM setup_credentials WHERE singleton = 1").Scan(&expectedDigest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			active, stateErr := setupActive(ctx, service.db)
			if stateErr != nil {
				return Authenticated{}, stateErr
			}
			if active {
				return Authenticated{}, ErrSetupComplete
			}
			return Authenticated{}, errSetupStateCorrupted
		}
		return Authenticated{}, fmt.Errorf("read setup credential: %w", err)
	}
	if subtle.ConstantTimeCompare(expectedDigest, providedDigest[:]) != 1 {
		_ = appendAudit(ctx, service.db, service.now().UnixMilli(), nil, "admin.setup", "denied", "system", "bootstrap", meta, map[string]any{"reason": "invalid_token"})
		return Authenticated{}, ErrInvalidSetupToken
	}

	passwordHash, err := hashPassword(input.Password)
	if err != nil {
		return Authenticated{}, fmt.Errorf("hash Owner password: %w", err)
	}
	ownerID, err := randomID()
	if err != nil {
		return Authenticated{}, err
	}
	session, sessionDigest, csrfDigest, err := service.newSession()
	if err != nil {
		return Authenticated{}, err
	}
	now := service.now().UnixMilli()

	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return Authenticated{}, fmt.Errorf("begin Owner setup: %w", err)
	}
	defer tx.Rollback()
	active, err = setupActive(ctx, tx)
	if err != nil {
		return Authenticated{}, err
	}
	if active {
		return Authenticated{}, ErrSetupComplete
	}
	var transactionDigest []byte
	if err := tx.QueryRowContext(ctx, "SELECT token_digest FROM setup_credentials WHERE singleton = 1").Scan(&transactionDigest); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Authenticated{}, ErrSetupComplete
		}
		return Authenticated{}, fmt.Errorf("lock setup credential: %w", err)
	}
	if subtle.ConstantTimeCompare(transactionDigest, providedDigest[:]) != 1 {
		return Authenticated{}, ErrInvalidSetupToken
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO admin_users (
    id, username, display_name, role, password_hash, active,
    password_changed_at, created_at, updated_at
) VALUES (?, ?, ?, 'owner', ?, 1, ?, ?, ?)`,
		ownerID, username, displayName, passwordHash, now, now, now,
	); err != nil {
		return Authenticated{}, fmt.Errorf("create initial Owner: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO admin_sessions (
    token_digest, admin_id, csrf_digest, expires_at, created_at, last_seen_at
) VALUES (?, ?, ?, ?, ?, ?)`,
		sessionDigest[:], ownerID, csrfDigest[:], session.ExpiresAt.UnixMilli(), now, now,
	); err != nil {
		return Authenticated{}, fmt.Errorf("create initial Owner session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO system_metadata (key, value, updated_at)
VALUES ('setup_state', 'active', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`); err != nil {
		return Authenticated{}, fmt.Errorf("mark setup complete: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM setup_credentials WHERE singleton = 1"); err != nil {
		return Authenticated{}, fmt.Errorf("consume setup credential: %w", err)
	}
	if err := appendAudit(ctx, tx, now, &ownerID, "admin.setup", "success", "admin_user", ownerID, meta, map[string]any{"role": ownerRole}); err != nil {
		return Authenticated{}, fmt.Errorf("write setup audit event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Authenticated{}, fmt.Errorf("commit Owner setup: %w", err)
	}
	if err := os.Remove(service.config.SetupTokenPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		// The database transition is authoritative and already committed. Never
		// turn a successful setup into a retryable-looking HTTP failure. ACTIVE
		// state makes the residual token unusable; an operator must safely remove
		// the file because later startups intentionally never delete this path.
		_ = appendAudit(ctx, service.db, service.now().UnixMilli(), &ownerID, "admin.setup_token_cleanup", "failure", "system", "bootstrap", meta, map[string]any{"reason": "remove_failed"})
	}
	return Authenticated{
		User:    User{ID: ownerID, Username: username, DisplayName: displayName, Role: ownerRole},
		Session: session,
	}, nil
}

// Login verifies an active administrator and records failure state without
// distinguishing unknown users from incorrect passwords.
func (service *Service) Login(ctx context.Context, input LoginInput, meta RequestMeta) (Authenticated, error) {
	username := strings.TrimSpace(input.Username)
	var user User
	var passwordHash string
	known := false
	if usernamePattern.MatchString(username) {
		err := service.db.QueryRowContext(ctx, `
SELECT id, username, display_name, role, password_hash
FROM admin_users WHERE username = ? COLLATE NOCASE AND active = 1`, username).
			Scan(&user.ID, &user.Username, &user.DisplayName, &user.Role, &passwordHash)
		known = err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Authenticated{}, fmt.Errorf("read administrator: %w", err)
		}
	}
	subject := unknownLoginSubject
	resourceID := ""
	verifier := passwordHash
	password := input.Password
	if known {
		subject = knownLoginSubject(user.ID)
		resourceID = user.ID
	} else {
		verifier = service.dummy
	}
	if len(password) > maximumPasswordBytes {
		// Keep oversized bodies out of the Argon input while preserving one
		// verification for timing and the selected known/unknown lock bucket.
		password = ""
	}
	if locked, retry, err := service.loginLocked(ctx, subject); err != nil {
		return Authenticated{}, err
	} else if locked {
		return Authenticated{}, &LockedError{RetryAfter: retry}
	}
	verified, err := verifyPassword(ctx, verifier, password)
	if err != nil {
		return Authenticated{}, err
	}
	if !verified || !known || len(input.Password) > maximumPasswordBytes {
		return service.failedLogin(ctx, subject, resourceID, meta)
	}

	session, sessionDigest, csrfDigest, err := service.newSession()
	if err != nil {
		return Authenticated{}, err
	}
	now := service.now().UnixMilli()
	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return Authenticated{}, fmt.Errorf("begin login: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
INSERT INTO admin_sessions (
    token_digest, admin_id, csrf_digest, expires_at, created_at, last_seen_at
)
SELECT ?, id, ?, ?, ?, ? FROM admin_users
WHERE id = ? AND active = 1 AND password_hash = ?`,
		sessionDigest[:], csrfDigest[:], session.ExpiresAt.UnixMilli(), now, now, user.ID, passwordHash,
	)
	if err != nil {
		return Authenticated{}, fmt.Errorf("create admin session: %w", err)
	}
	// A local recovery can commit while Argon verification runs outside this
	// transaction. Bind issuance to the exact verified hash, including its salt;
	// even recovery to the same password invalidates an in-flight verification.
	changed, err := result.RowsAffected()
	if err != nil {
		return Authenticated{}, fmt.Errorf("read created session count: %w", err)
	}
	if changed != 1 {
		// 密码在 Argon 验证期间被轮换/恢复：与其它拒绝路径一致地留审计。
		// 先回滚本事务再写审计，避免两个写事务互等（SQLITE_BUSY）；不计入
		// 失败锁定，避免惩罚正常轮换密码的合法用户。
		if err := tx.Rollback(); err != nil {
			return Authenticated{}, fmt.Errorf("roll back login: %w", err)
		}
		if auditErr := service.recordLoginDeniedAudit(ctx, user.ID, meta, "rotated_during_verification"); auditErr != nil {
			return Authenticated{}, auditErr
		}
		return Authenticated{}, ErrInvalidCredentials
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM admin_login_attempts WHERE subject_digest = ?", subject[:]); err != nil {
		return Authenticated{}, fmt.Errorf("clear login failures: %w", err)
	}
	if err := appendAudit(ctx, tx, now, &user.ID, "admin.login", "success", "admin_user", user.ID, meta, nil); err != nil {
		return Authenticated{}, fmt.Errorf("write login audit event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Authenticated{}, fmt.Errorf("commit login: %w", err)
	}
	return Authenticated{User: user, Session: session}, nil
}

// Authenticate validates a session token and returns its active user.
func (service *Service) Authenticate(ctx context.Context, rawToken string) (User, error) {
	digest, valid := decodeAndDigestToken(rawToken)
	if !valid {
		return User{}, ErrUnauthorized
	}
	var user User
	var expiresAt, lastSeenAt int64
	err := service.db.QueryRowContext(ctx, `
SELECT u.id, u.username, u.display_name, u.role, s.expires_at, s.last_seen_at
FROM admin_sessions s
JOIN admin_users u ON u.id = s.admin_id
WHERE s.token_digest = ? AND s.revoked_at IS NULL AND u.active = 1`, digest[:]).
		Scan(&user.ID, &user.Username, &user.DisplayName, &user.Role, &expiresAt, &lastSeenAt)
	now := service.now()
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (expiresAt <= now.UnixMilli() || lastSeenAt <= now.Add(-service.config.SessionIdleTTL).UnixMilli())) {
		return User{}, ErrUnauthorized
	}
	if err != nil {
		return User{}, fmt.Errorf("authenticate admin session: %w", err)
	}
	// Refreshing last_seen_at is best effort: authentication was already
	// established from authoritative state, and a transient refresh failure
	// should not turn a valid request into a misleading 401.
	_, _ = service.db.ExecContext(ctx, `
UPDATE admin_sessions SET last_seen_at = ?
WHERE token_digest = ? AND revoked_at IS NULL`, now.UnixMilli(), digest[:])
	return user, nil
}

// ValidateCSRF binds the readable CSRF cookie/header value to the opaque
// authenticated session stored in SQLite.
func (service *Service) ValidateCSRF(ctx context.Context, rawSession, rawCSRF string) error {
	sessionDigest, sessionValid := decodeAndDigestToken(rawSession)
	csrfDigest, csrfValid := decodeAndDigestToken(rawCSRF)
	if !sessionValid || !csrfValid {
		return ErrInvalidCSRF
	}
	var expected []byte
	err := service.db.QueryRowContext(ctx, `
SELECT csrf_digest FROM admin_sessions
WHERE token_digest = ? AND revoked_at IS NULL AND expires_at > ? AND last_seen_at > ?`,
		sessionDigest[:], service.now().UnixMilli(), service.now().Add(-service.config.SessionIdleTTL).UnixMilli()).Scan(&expected)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidCSRF
	}
	if err != nil {
		return fmt.Errorf("validate CSRF token: %w", err)
	}
	if subtle.ConstantTimeCompare(expected, csrfDigest[:]) != 1 {
		return ErrInvalidCSRF
	}
	return nil
}

// Logout revokes the current session. CSRF and authentication must already
// have been validated by the HTTP boundary.
func (service *Service) Logout(ctx context.Context, rawSession string, user User, meta RequestMeta) error {
	digest, valid := decodeAndDigestToken(rawSession)
	if !valid {
		return ErrUnauthorized
	}
	now := service.now().UnixMilli()
	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin logout: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
UPDATE admin_sessions SET revoked_at = ?
WHERE token_digest = ? AND revoked_at IS NULL`, now, digest[:])
	if err != nil {
		return fmt.Errorf("revoke admin session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read revoked session count: %w", err)
	}
	if changed != 1 {
		return ErrUnauthorized
	}
	if err := appendAudit(ctx, tx, now, &user.ID, "admin.logout", "success", "admin_session", "current", meta, nil); err != nil {
		return fmt.Errorf("write logout audit event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit logout: %w", err)
	}
	return nil
}

// ResetOwnerPassword is intentionally local-service only. It changes an
// active Owner password and revokes every pre-existing session for that Owner.
func (service *Service) ResetOwnerPassword(ctx context.Context, username, password string) error {
	username = strings.TrimSpace(username)
	if !usernamePattern.MatchString(username) {
		return errors.Join(ErrInvalidInput, errors.New("invalid username"))
	}
	passwordHash, err := hashPassword(password)
	if err != nil {
		return errors.Join(ErrInvalidInput, err)
	}
	now := service.now().UnixMilli()
	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin Owner recovery: %w", err)
	}
	defer tx.Rollback()
	var ownerID string
	if err := tx.QueryRowContext(ctx, `
SELECT id FROM admin_users
WHERE username = ? COLLATE NOCASE AND role = 'owner' AND active = 1`, username).Scan(&ownerID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerNotFound
		}
		return fmt.Errorf("find Owner: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE admin_users
SET password_hash = ?, password_changed_at = ?, updated_at = ?
WHERE id = ?`, passwordHash, now, now, ownerID); err != nil {
		return fmt.Errorf("reset Owner password: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE admin_sessions SET revoked_at = ?
WHERE admin_id = ? AND revoked_at IS NULL`, now, ownerID); err != nil {
		return fmt.Errorf("revoke Owner sessions: %w", err)
	}
	subject := knownLoginSubject(ownerID)
	if _, err := tx.ExecContext(ctx, "DELETE FROM admin_login_attempts WHERE subject_digest = ?", subject[:]); err != nil {
		return fmt.Errorf("clear Owner login lock: %w", err)
	}
	if err := appendAudit(ctx, tx, now, &ownerID, "admin.password_recovery", "success", "admin_user", ownerID, RequestMeta{RemoteAddr: "local-cli"}, map[string]any{"sessions_revoked": true}); err != nil {
		return fmt.Errorf("write recovery audit event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Owner recovery: %w", err)
	}
	return nil
}

// recordLoginDeniedAudit 在独立事务里补一条登录拒绝审计，供主登录事务
// 已注定回滚的拒绝路径使用（如密码在验证期间被轮换）。
func (service *Service) recordLoginDeniedAudit(ctx context.Context, adminID string, meta RequestMeta, reason string) error {
	now := service.now().UnixMilli()
	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin login audit: %w", err)
	}
	defer tx.Rollback()
	if err := appendAudit(ctx, tx, now, &adminID, "admin.login", "denied", "admin_user", adminID, meta, map[string]any{"reason": reason}); err != nil {
		return fmt.Errorf("write login audit event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit login audit: %w", err)
	}
	return nil
}

func (service *Service) failedLogin(ctx context.Context, subject [32]byte, resourceID string, meta RequestMeta) (Authenticated, error) {
	now := service.now()
	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return Authenticated{}, fmt.Errorf("begin login failure update: %w", err)
	}
	defer tx.Rollback()

	var attempts int
	var lockedUntil int64
	err = tx.QueryRowContext(ctx, `
SELECT failed_attempts, locked_until
FROM admin_login_attempts WHERE subject_digest = ?`, subject[:]).Scan(&attempts, &lockedUntil)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Authenticated{}, fmt.Errorf("read login failure state: %w", err)
	}
	if lockedUntil > now.UnixMilli() {
		return Authenticated{}, &LockedError{RetryAfter: time.UnixMilli(lockedUntil).Sub(now)}
	}
	if errors.Is(err, sql.ErrNoRows) || lockedUntil > 0 {
		attempts = 0
	}
	attempts++
	lockedUntil = 0
	transitionedToLock := attempts >= service.config.LoginMaxFails
	if transitionedToLock {
		lockedUntil = now.Add(service.config.Lockout).UnixMilli()
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO admin_login_attempts (subject_digest, failed_attempts, locked_until, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(subject_digest) DO UPDATE SET
    failed_attempts = excluded.failed_attempts,
    locked_until = excluded.locked_until,
    updated_at = excluded.updated_at`,
		subject[:], attempts, lockedUntil, now.UnixMilli()); err != nil {
		return Authenticated{}, fmt.Errorf("record login failure: %w", err)
	}
	outcome := "failure"
	reason := "invalid_credentials"
	if transitionedToLock {
		outcome = "denied"
		reason = "locked"
	}
	if err := appendAudit(ctx, tx, now.UnixMilli(), nil, "admin.login", outcome, "admin_user", resourceID, meta, map[string]any{"reason": reason, "failed_attempts": attempts}); err != nil {
		return Authenticated{}, fmt.Errorf("write failed login audit event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Authenticated{}, fmt.Errorf("commit login failure update: %w", err)
	}
	if transitionedToLock {
		return Authenticated{}, &LockedError{RetryAfter: service.config.Lockout}
	}
	delay := exponentialDelay(service.config.LoginBaseDelay, attempts)
	if delay > 0 {
		if err := service.wait(ctx, delay); err != nil {
			return Authenticated{}, err
		}
	}
	return Authenticated{}, ErrInvalidCredentials
}

func (service *Service) loginLocked(ctx context.Context, subject [32]byte) (bool, time.Duration, error) {
	var lockedUntil int64
	err := service.db.QueryRowContext(ctx, `
SELECT locked_until FROM admin_login_attempts WHERE subject_digest = ?`, subject[:]).Scan(&lockedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read login lock: %w", err)
	}
	retry := time.UnixMilli(lockedUntil).Sub(service.now())
	if retry <= 0 {
		return false, 0, nil
	}
	return true, retry, nil
}

func exponentialDelay(base time.Duration, attempts int) time.Duration {
	if base <= 0 || attempts <= 0 {
		return 0
	}
	shift := attempts - 1
	if shift > 10 {
		shift = 10
	}
	delay := base * time.Duration(1<<shift)
	if delay > 2*time.Second {
		return 2 * time.Second
	}
	return delay
}

func (service *Service) newSession() (Session, [32]byte, [32]byte, error) {
	Token, err := randomToken()
	if err != nil {
		return Session{}, [32]byte{}, [32]byte{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return Session{}, [32]byte{}, [32]byte{}, err
	}
	tokenDigest, _ := decodeAndDigestToken(Token)
	csrfDigest, _ := decodeAndDigestToken(csrf)
	return Session{Token: Token, CSRFToken: csrf, ExpiresAt: service.now().Add(service.config.SessionAbsoluteTTL)}, tokenDigest, csrfDigest, nil
}

func (service *Service) ensureSetupCredential(ctx context.Context) error {
	service.setupMu.Lock()
	defer service.setupMu.Unlock()
	tx, err := service.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin setup credential initialization: %w", err)
	}
	defer tx.Rollback()
	active, err := setupActive(ctx, tx)
	if err != nil {
		return err
	}
	if active {
		if _, err := tx.ExecContext(ctx, "DELETE FROM setup_credentials"); err != nil {
			return fmt.Errorf("remove obsolete setup credential: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit active setup state: %w", err)
		}
		return nil
	}

	var stored []byte
	err = tx.QueryRowContext(ctx, "SELECT token_digest FROM setup_credentials WHERE singleton = 1").Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read stored setup digest: %w", err)
	}
	if err == nil {
		token, readErr := readSecretFile(service.config.SetupTokenPath)
		if readErr != nil {
			return fmt.Errorf("setup credential file and database digest are inconsistent: %w", readErr)
		}
		digest, valid := decodeAndDigestToken(token)
		if !valid || subtle.ConstantTimeCompare(stored, digest[:]) != 1 {
			return errors.New("setup credential file and database digest are inconsistent")
		}
		if commitErr := tx.Commit(); commitErr != nil {
			return fmt.Errorf("commit setup credential check: %w", commitErr)
		}
		return nil
	}
	if _, statErr := os.Lstat(service.config.SetupTokenPath); statErr == nil {
		return errors.New("setup credential file exists without a database digest")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("inspect setup token file: %w", statErr)
	}

	token, err := randomToken()
	if err != nil {
		return err
	}
	if err := writeSecretFile(service.config.SetupTokenPath, token); err != nil {
		return err
	}
	credentialCommitted := false
	defer func() {
		if !credentialCommitted {
			_ = os.Remove(service.config.SetupTokenPath)
		}
	}()
	digest, _ := decodeAndDigestToken(token)
	if _, err := tx.ExecContext(ctx, `
INSERT INTO setup_credentials (singleton, token_digest, created_at)
VALUES (1, ?, ?)
ON CONFLICT(singleton) DO UPDATE SET
    token_digest = excluded.token_digest,
    created_at = excluded.created_at`, digest[:], service.now().UnixMilli()); err != nil {
		return fmt.Errorf("store setup credential digest: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit setup credential initialization: %w", err)
	}
	credentialCommitted = true
	return nil
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func setupActive(ctx context.Context, query queryer) (bool, error) {
	var activeOwners int
	var state string
	err := query.QueryRowContext(ctx, `
SELECT
    (SELECT COUNT(*) FROM admin_users WHERE role = 'owner' AND active = 1),
    COALESCE((SELECT value FROM system_metadata WHERE key = 'setup_state'), '')`).Scan(&activeOwners, &state)
	if err != nil {
		return false, fmt.Errorf("read setup state: %w", err)
	}
	if state != "" && state != "active" {
		return false, fmt.Errorf("%w: unknown state %q", errSetupStateCorrupted, state)
	}
	if (state == "active") != (activeOwners > 0) {
		return false, fmt.Errorf("%w: state=%q active_owners=%d", errSetupStateCorrupted, state, activeOwners)
	}
	return state == "active", nil
}

func validateIdentity(username, displayName string) (string, string, error) {
	username = strings.TrimSpace(username)
	if !usernamePattern.MatchString(username) {
		return "", "", errors.New("username must be 3-64 ASCII letters, digits, dots, underscores, or hyphens")
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = username
	}
	if len(displayName) > 128 {
		return "", "", errors.New("display_name must not exceed 128 bytes")
	}
	return username, displayName, nil
}

func knownLoginSubject(adminID string) [32]byte {
	return sha256.Sum256([]byte("tokenmanager:admin-login:known:" + adminID))
}

func waitForDelay(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func decodeAndDigestToken(token string) ([32]byte, bool) {
	var empty [32]byte
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(decoded) != secretBytes {
		return empty, false
	}
	return sha256.Sum256([]byte(token)), true
}

func randomToken() (string, error) {
	bytes := make([]byte, secretBytes)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate secure token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(bytes), nil
}

func randomID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generate identifier: %w", err)
	}
	return fmt.Sprintf("%x", bytes), nil
}

func readSecretFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("setup token path is not a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return "", fmt.Errorf("setup token permissions are %04o, want 0600", info.Mode().Perm())
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(contents) > 256 {
		return "", errors.New("setup token file is too large")
	}
	return strings.TrimSpace(string(contents)), nil
}

func writeSecretFile(path, token string) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create setup token directory: %w", err)
	}
	directoryInfo, err := os.Lstat(directory)
	if err != nil {
		return fmt.Errorf("inspect setup token directory: %w", err)
	}
	if !directoryInfo.IsDir() || directoryInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("setup token parent is not a regular directory")
	}
	// Never chmod an existing shared directory such as /tmp. A setup secret
	// must instead live in a directory that is already private to the service.
	if directoryInfo.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("setup token directory permissions are %04o; group and other access must be disabled", directoryInfo.Mode().Perm())
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("exclusively create setup token file: %w", err)
	}
	removeOnFailure := true
	defer func() {
		file.Close()
		if removeOnFailure {
			_ = os.Remove(path)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("restrict setup token file: %w", err)
	}
	if _, err := file.WriteString(token + "\n"); err != nil {
		return fmt.Errorf("write setup token file: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync setup token file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close setup token file: %w", err)
	}
	// 与 masterkey 写盘对齐：目录项落盘后才算持久化成功。否则数据库已提交
	// digest 而文件在崩溃中丢失时，服务将因 digest 不一致永远拒绝启动。
	if err := syncDirectory(directory); err != nil {
		return err
	}
	removeOnFailure = false
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open setup token directory for sync: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync setup token directory: %w", err)
	}
	return nil
}
