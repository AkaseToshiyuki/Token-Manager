package catalog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// MutationHook is invoked before a catalog configuration transaction commits.
// A later audit integration can insert its success event through the same tx.
type MutationHook interface {
	WithinCatalogTransaction(context.Context, *sql.Tx, Mutation) error
}

type MutationHookFunc func(context.Context, *sql.Tx, Mutation) error

func (function MutationHookFunc) WithinCatalogTransaction(ctx context.Context, tx *sql.Tx, mutation Mutation) error {
	return function(ctx, tx, mutation)
}

type Option func(*Repository) error

func WithClock(clock func() time.Time) Option {
	return func(repository *Repository) error {
		if clock == nil {
			return fmt.Errorf("%w: clock must not be nil", ErrInvalidInput)
		}
		repository.now = clock
		return nil
	}
}

func WithIDGenerator(generator func() (string, error)) Option {
	return func(repository *Repository) error {
		if generator == nil {
			return fmt.Errorf("%w: id generator must not be nil", ErrInvalidInput)
		}
		repository.newID = generator
		return nil
	}
}

func WithMutationHook(hook MutationHook) Option {
	return func(repository *Repository) error {
		if hook == nil {
			return fmt.Errorf("%w: mutation hook must not be nil", ErrInvalidInput)
		}
		repository.hook = hook
		return nil
	}
}

// Repository owns short SQLite transactions only. Callers must complete DNS,
// HTTP probes, and response parsing before invoking its mutation methods.
type Repository struct {
	db     *sql.DB
	cipher credentialCipher
	now    func() time.Time
	newID  func() (string, error)
	hook   MutationHook
}

func NewRepository(db *sql.DB, masterKey []byte, options ...Option) (*Repository, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database must not be nil", ErrInvalidInput)
	}
	ciphertext, err := newCredentialCipher(masterKey)
	if err != nil {
		return nil, err
	}
	repository := &Repository{
		db:     db,
		cipher: ciphertext,
		now:    time.Now,
		newID:  randomID,
	}
	for _, option := range options {
		if option == nil {
			return nil, fmt.Errorf("%w: repository option must not be nil", ErrInvalidInput)
		}
		if err := option(repository); err != nil {
			return nil, err
		}
	}
	return repository, nil
}

func (repository *Repository) Create(ctx context.Context, input CreateBackendInput) (Backend, error) {
	if err := validateBackendFields(input.Name, input.BaseURL, input.ConfiguredProvider, input.EffectiveProvider, input.ProviderConfidence); err != nil {
		return Backend{}, err
	}
	if input.Credential.Type == "" {
		input.Credential.Type = CredentialNone
	}
	if err := validateCredential(input.Credential); err != nil {
		return Backend{}, err
	}
	backendID, err := repository.newID()
	if err != nil {
		return Backend{}, fmt.Errorf("generate Backend id: %w", err)
	}
	if strings.TrimSpace(backendID) == "" {
		return Backend{}, fmt.Errorf("%w: generated Backend id is empty", ErrInvalidInput)
	}

	var envelope *credentialEnvelope
	if input.Credential.Type == CredentialBearer {
		secret := append([]byte(nil), input.Credential.Secret...)
		defer clearBytes(secret)
		sealed, err := repository.cipher.encrypt(backendID, CredentialBearer, secret)
		if err != nil {
			return Backend{}, fmt.Errorf("encrypt Backend credential: %w", err)
		}
		envelope = &sealed
	}
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Backend{}, fmt.Errorf("begin Backend creation: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
INSERT INTO backends (
    id, name, base_url, configured_provider, effective_provider,
    provider_confidence, enabled, revision, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
		backendID, input.Name, input.BaseURL, input.ConfiguredProvider,
		nullableProvider(input.EffectiveProvider), nullableConfidence(input.ProviderConfidence),
		boolInteger(input.Enabled), now, now)
	if err != nil {
		return Backend{}, mapCatalogWriteError("create Backend", err)
	}
	if envelope != nil {
		if err := insertCredential(ctx, tx, backendID, *envelope, now); err != nil {
			return Backend{}, err
		}
	}
	initialHealth := HealthUnknown
	if !input.Enabled {
		initialHealth = HealthDisabled
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO backend_health (
    backend_id, health_state, circuit_state, consecutive_failures,
    consecutive_successes, last_reason_code, backend_revision, updated_at
) VALUES (?, ?, 'closed', 0, 0, '', 1, ?)`, backendID, initialHealth, now); err != nil {
		return Backend{}, fmt.Errorf("create Backend health state: %w", err)
	}
	changed := []string{"name", "base_url", "configured_provider", "effective_provider", "provider_confidence", "enabled", "credential"}
	if err := repository.runHook(ctx, tx, Mutation{Kind: MutationCreate, BackendID: backendID, Revision: 1, ChangedFields: changed}); err != nil {
		return Backend{}, err
	}
	created, err := backendByID(ctx, tx, backendID, false)
	if err != nil {
		return Backend{}, err
	}
	if err := tx.Commit(); err != nil {
		return Backend{}, fmt.Errorf("commit Backend creation: %w", err)
	}
	return created, nil
}

func (repository *Repository) Get(ctx context.Context, backendID string) (Backend, error) {
	if strings.TrimSpace(backendID) == "" {
		return Backend{}, fmt.Errorf("%w: Backend id must not be empty", ErrInvalidInput)
	}
	return backendByID(ctx, repository.db, backendID, false)
}

func (repository *Repository) List(ctx context.Context) ([]Backend, error) {
	rows, err := repository.db.QueryContext(ctx, backendSelect+`
WHERE b.archived_at IS NULL
ORDER BY b.name COLLATE NOCASE, b.id`)
	if err != nil {
		return nil, fmt.Errorf("list Backends: %w", err)
	}
	defer rows.Close()
	backends := make([]Backend, 0)
	for rows.Next() {
		backend, err := scanBackend(rows)
		if err != nil {
			return nil, fmt.Errorf("scan Backend: %w", err)
		}
		backends = append(backends, backend)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Backends: %w", err)
	}
	return backends, nil
}

// Update changes the non-credential catalog fields and deliberately preserves
// the existing credential.
func (repository *Repository) Update(ctx context.Context, backendID string, expectedRevision int64, input UpdateBackendInput) (Backend, error) {
	if err := validateBackendFields(input.Name, input.BaseURL, input.ConfiguredProvider, input.EffectiveProvider, input.ProviderConfidence); err != nil {
		return Backend{}, err
	}
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	changed := changedBackendFields(current, input)
	if len(changed) == 0 {
		return Backend{}, ErrNoChanges
	}
	newRevision := current.Revision + 1
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET
    name = ?, base_url = ?, configured_provider = ?, effective_provider = ?,
    provider_confidence = ?, revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		input.Name, input.BaseURL, input.ConfiguredProvider, nullableProvider(input.EffectiveProvider),
		nullableConfidence(input.ProviderConfidence), newRevision, repository.now().UTC().UnixMilli(),
		backendID, expectedRevision)
	if err != nil {
		return Backend{}, mapCatalogWriteError("update Backend", err)
	}
	if err := requireOneRow(result); err != nil {
		return Backend{}, err
	}
	connectionChanged := current.BaseURL != input.BaseURL || current.ConfiguredProvider != input.ConfiguredProvider
	if connectionChanged {
		if err := resetHealth(ctx, tx, backendID, current.Enabled, newRevision, repository.now().UTC().UnixMilli()); err != nil {
			return Backend{}, err
		}
	} else if err := advanceHealthRevision(ctx, tx, backendID, newRevision, repository.now().UTC().UnixMilli()); err != nil {
		return Backend{}, err
	}
	if err := repository.runHook(ctx, tx, Mutation{Kind: MutationUpdate, BackendID: backendID, Revision: newRevision, ChangedFields: changed}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "Backend update")
}

func (repository *Repository) Enable(ctx context.Context, backendID string, expectedRevision int64) (Backend, error) {
	return repository.setEnabled(ctx, backendID, expectedRevision, true)
}

func (repository *Repository) Disable(ctx context.Context, backendID string, expectedRevision int64) (Backend, error) {
	return repository.setEnabled(ctx, backendID, expectedRevision, false)
}

func (repository *Repository) setEnabled(ctx context.Context, backendID string, expectedRevision int64, enabled bool) (Backend, error) {
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	if current.Enabled == enabled {
		return Backend{}, ErrNoChanges
	}
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET enabled = ?, revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		boolInteger(enabled), newRevision, now, backendID, expectedRevision)
	if err != nil {
		return Backend{}, fmt.Errorf("change Backend enabled state: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return Backend{}, err
	}
	if err := resetHealth(ctx, tx, backendID, enabled, newRevision, now); err != nil {
		return Backend{}, err
	}
	kind := MutationDisable
	if enabled {
		kind = MutationEnable
	}
	if err := repository.runHook(ctx, tx, Mutation{Kind: kind, BackendID: backendID, Revision: newRevision, ChangedFields: []string{"enabled"}}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "Backend enabled-state update")
}

func (repository *Repository) ReplaceBearerCredential(ctx context.Context, backendID string, expectedRevision int64, secretInput []byte) (Backend, error) {
	credential := BearerCredential(secretInput)
	if err := validateCredential(credential); err != nil {
		return Backend{}, err
	}
	secret := append([]byte(nil), secretInput...)
	defer clearBytes(secret)
	envelope, err := repository.cipher.encrypt(backendID, CredentialBearer, secret)
	if err != nil {
		return Backend{}, fmt.Errorf("encrypt Backend credential: %w", err)
	}
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`, newRevision, now, backendID, expectedRevision)
	if err != nil {
		return Backend{}, fmt.Errorf("advance Backend credential revision: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return Backend{}, err
	}
	if err := upsertCredential(ctx, tx, backendID, envelope, now); err != nil {
		return Backend{}, err
	}
	if err := resetHealth(ctx, tx, backendID, current.Enabled, newRevision, now); err != nil {
		return Backend{}, err
	}
	if err := repository.runHook(ctx, tx, Mutation{Kind: MutationReplaceCredential, BackendID: backendID, Revision: newRevision, ChangedFields: []string{"credential"}}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "Backend credential replacement")
}

func (repository *Repository) ClearCredential(ctx context.Context, backendID string, expectedRevision int64) (Backend, error) {
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	if !current.Credential.Configured {
		return Backend{}, ErrNoChanges
	}
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`, newRevision, now, backendID, expectedRevision)
	if err != nil {
		return Backend{}, fmt.Errorf("advance Backend credential revision: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return Backend{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM backend_credentials WHERE backend_id = ?", backendID); err != nil {
		return Backend{}, fmt.Errorf("clear Backend credential: %w", err)
	}
	if err := resetHealth(ctx, tx, backendID, current.Enabled, newRevision, now); err != nil {
		return Backend{}, err
	}
	if err := repository.runHook(ctx, tx, Mutation{Kind: MutationClearCredential, BackendID: backendID, Revision: newRevision, ChangedFields: []string{"credential"}}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "Backend credential clear")
}

func (repository *Repository) Archive(ctx context.Context, backendID string, expectedRevision int64) error {
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET enabled = 0, revision = ?, updated_at = ?, archived_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`, newRevision, now, now, backendID, expectedRevision)
	if err != nil {
		return fmt.Errorf("archive Backend: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return err
	}
	if err := resetHealth(ctx, tx, backendID, false, newRevision, now); err != nil {
		return err
	}
	if err := repository.runHook(ctx, tx, Mutation{Kind: MutationArchive, BackendID: backendID, Revision: newRevision, ChangedFields: []string{"enabled", "archived_at"}}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Backend archive: %w", err)
	}
	return nil
}

func (repository *Repository) beginMutation(ctx context.Context, backendID string, expectedRevision int64) (*sql.Tx, Backend, error) {
	if strings.TrimSpace(backendID) == "" || expectedRevision < 1 {
		return nil, Backend{}, fmt.Errorf("%w: Backend id and positive revision are required", ErrInvalidInput)
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, Backend{}, fmt.Errorf("begin Backend mutation: %w", err)
	}
	backend, err := backendByID(ctx, tx, backendID, false)
	if err != nil {
		tx.Rollback()
		return nil, Backend{}, err
	}
	if backend.Revision != expectedRevision {
		tx.Rollback()
		return nil, Backend{}, ErrRevisionConflict
	}
	return tx, backend, nil
}

func (repository *Repository) runHook(ctx context.Context, tx *sql.Tx, mutation Mutation) error {
	if repository.hook == nil {
		return nil
	}
	mutation.ChangedFields = append([]string(nil), mutation.ChangedFields...)
	if err := repository.hook.WithinCatalogTransaction(ctx, tx, mutation); err != nil {
		return fmt.Errorf("catalog mutation hook: %w", err)
	}
	return nil
}

const backendSelect = `
SELECT
    b.id, b.name, b.base_url, b.configured_provider,
    COALESCE(b.effective_provider, ''), COALESCE(b.provider_confidence, ''),
    b.enabled, b.revision, b.created_at, b.updated_at, b.archived_at,
    COALESCE(c.credential_type, 'none'),
    CASE WHEN c.backend_id IS NULL THEN 0 ELSE 1 END
FROM backends AS b
LEFT JOIN backend_credentials AS c ON c.backend_id = b.id
`

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type rowScanner interface {
	Scan(...any) error
}

func backendByID(ctx context.Context, query queryRower, backendID string, includeArchived bool) (Backend, error) {
	condition := "WHERE b.id = ? AND b.archived_at IS NULL"
	if includeArchived {
		condition = "WHERE b.id = ?"
	}
	backend, err := scanBackend(query.QueryRowContext(ctx, backendSelect+condition, backendID))
	if errors.Is(err, sql.ErrNoRows) {
		return Backend{}, ErrBackendNotFound
	}
	if err != nil {
		return Backend{}, fmt.Errorf("read Backend: %w", err)
	}
	return backend, nil
}

func scanBackend(scanner rowScanner) (Backend, error) {
	var backend Backend
	var enabled int
	var archived sql.NullInt64
	var credentialType string
	var credentialConfigured int
	if err := scanner.Scan(
		&backend.ID, &backend.Name, &backend.BaseURL, &backend.ConfiguredProvider,
		&backend.EffectiveProvider, &backend.ProviderConfidence, &enabled,
		&backend.Revision, &backend.CreatedAt, &backend.UpdatedAt, &archived,
		&credentialType, &credentialConfigured,
	); err != nil {
		return Backend{}, err
	}
	backend.Enabled = enabled == 1
	if archived.Valid {
		backend.ArchivedAt = &archived.Int64
	}
	backend.Credential = CredentialView{Type: CredentialType(credentialType), Configured: credentialConfigured == 1}
	return backend, nil
}

func commitAndRead(ctx context.Context, tx *sql.Tx, backendID string, includeArchived bool, operation string) (Backend, error) {
	backend, err := backendByID(ctx, tx, backendID, includeArchived)
	if err != nil {
		return Backend{}, err
	}
	if err := tx.Commit(); err != nil {
		return Backend{}, fmt.Errorf("commit %s: %w", operation, err)
	}
	return backend, nil
}

func insertCredential(ctx context.Context, tx *sql.Tx, backendID string, envelope credentialEnvelope, now int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO backend_credentials (
    backend_id, credential_type, key_id, envelope_version,
    algorithm, nonce, ciphertext, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		backendID, envelope.Type, envelope.KeyID, envelope.EnvelopeVersion,
		envelope.Algorithm, envelope.Nonce, envelope.Ciphertext, now, now)
	if err != nil {
		return fmt.Errorf("store Backend credential: %w", err)
	}
	return nil
}

func upsertCredential(ctx context.Context, tx *sql.Tx, backendID string, envelope credentialEnvelope, now int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO backend_credentials (
    backend_id, credential_type, key_id, envelope_version,
    algorithm, nonce, ciphertext, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(backend_id) DO UPDATE SET
    credential_type = excluded.credential_type,
    key_id = excluded.key_id,
    envelope_version = excluded.envelope_version,
    algorithm = excluded.algorithm,
    nonce = excluded.nonce,
    ciphertext = excluded.ciphertext,
    updated_at = excluded.updated_at`,
		backendID, envelope.Type, envelope.KeyID, envelope.EnvelopeVersion,
		envelope.Algorithm, envelope.Nonce, envelope.Ciphertext, now, now)
	if err != nil {
		return fmt.Errorf("replace Backend credential: %w", err)
	}
	return nil
}

func resetHealth(ctx context.Context, tx *sql.Tx, backendID string, enabled bool, revision, now int64) error {
	health := HealthUnknown
	if !enabled {
		health = HealthDisabled
	}
	_, err := tx.ExecContext(ctx, `
UPDATE backend_health SET
    health_state = ?, circuit_state = 'closed', consecutive_failures = 0,
    consecutive_successes = 0, last_probe_at = NULL, last_success_at = NULL,
    last_latency_ms = NULL, last_reason_code = '', circuit_open_until = NULL,
    backend_revision = ?, updated_at = ?
WHERE backend_id = ?`, health, revision, now, backendID)
	if err != nil {
		return fmt.Errorf("reset Backend health state: %w", err)
	}
	return nil
}

func advanceHealthRevision(ctx context.Context, tx *sql.Tx, backendID string, revision, now int64) error {
	_, err := tx.ExecContext(ctx, `
UPDATE backend_health SET backend_revision = ?, updated_at = ? WHERE backend_id = ?`, revision, now, backendID)
	if err != nil {
		return fmt.Errorf("advance Backend health revision: %w", err)
	}
	return nil
}

func validateBackendFields(name, baseURL string, configured, effective Provider, confidence ProviderConfidence) error {
	if name == "" || name != strings.TrimSpace(name) || len(name) > 128 {
		return fmt.Errorf("%w: Backend name must contain 1-128 bytes without surrounding whitespace", ErrInvalidInput)
	}
	if baseURL == "" || baseURL != strings.TrimSpace(baseURL) || len(baseURL) > 2048 {
		return fmt.Errorf("%w: canonical Backend URL must contain 1-2048 bytes", ErrInvalidInput)
	}
	if !validConfiguredProvider(configured) {
		return fmt.Errorf("%w: unsupported configured provider", ErrInvalidInput)
	}
	if (effective == "") != (confidence == "") {
		return fmt.Errorf("%w: effective provider and confidence must be set together", ErrInvalidInput)
	}
	if effective != "" && !validEffectiveProvider(effective) {
		return fmt.Errorf("%w: unsupported effective provider", ErrInvalidInput)
	}
	if configured != ProviderAuto && effective != "" && effective != configured {
		return fmt.Errorf("%w: explicit configured provider must remain the effective provider", ErrInvalidInput)
	}
	if confidence != "" && !validConfidence(confidence) {
		return fmt.Errorf("%w: unsupported provider confidence", ErrInvalidInput)
	}
	return nil
}

func validConfiguredProvider(provider Provider) bool {
	return provider == ProviderAuto || validEffectiveProvider(provider)
}

func validEffectiveProvider(provider Provider) bool {
	return provider == ProviderLlamaCPP || provider == ProviderVLLM || provider == ProviderGenericOpenAI
}

func validConfidence(confidence ProviderConfidence) bool {
	return confidence == ConfidenceHigh || confidence == ConfidenceMedium || confidence == ConfidenceLow
}

func changedBackendFields(current Backend, input UpdateBackendInput) []string {
	changed := make([]string, 0, 5)
	if current.Name != input.Name {
		changed = append(changed, "name")
	}
	if current.BaseURL != input.BaseURL {
		changed = append(changed, "base_url")
	}
	if current.ConfiguredProvider != input.ConfiguredProvider {
		changed = append(changed, "configured_provider")
	}
	if current.EffectiveProvider != input.EffectiveProvider {
		changed = append(changed, "effective_provider")
	}
	if current.ProviderConfidence != input.ProviderConfidence {
		changed = append(changed, "provider_confidence")
	}
	return changed
}

func nullableProvider(provider Provider) any {
	if provider == "" {
		return nil
	}
	return provider
}

func nullableConfidence(confidence ProviderConfidence) any {
	if confidence == "" {
		return nil
	}
	return confidence
}

func boolInteger(value bool) int {
	if value {
		return 1
	}
	return 0
}

func requireOneRow(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read catalog mutation result: %w", err)
	}
	if affected != 1 {
		return ErrRevisionConflict
	}
	return nil
}

func mapCatalogWriteError(operation string, err error) error {
	var sqliteError *sqlite.Error
	if errors.As(err, &sqliteError) && sqliteError.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return errors.Join(ErrBackendConflict, fmt.Errorf("%s: active Backend name or URL already exists", operation))
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func randomID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}
