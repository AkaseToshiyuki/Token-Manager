package catalog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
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
	if err := validateBackendFields(input.Name, input.BaseURL, input.ConfiguredProvider, input.EffectiveProvider, input.ProviderConfidence, input.Enabled); err != nil {
		return Backend{}, err
	}
	if input.Enabled {
		return Backend{}, ErrVerifiedProbeRequired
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
	// Canonicalization and all input-only validation happen before the write
	// transaction.  Enabled-state validation is repeated after reading the
	// revision-protected row below.
	if err := validateBackendFields(input.Name, input.BaseURL, input.ConfiguredProvider, input.EffectiveProvider, input.ProviderConfidence, false); err != nil {
		return Backend{}, err
	}
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	if err := validateBackendFields(input.Name, input.BaseURL, input.ConfiguredProvider, input.EffectiveProvider, input.ProviderConfidence, current.Enabled); err != nil {
		return Backend{}, err
	}
	changed := changedBackendFields(current, input)
	if len(changed) == 0 {
		return Backend{}, ErrNoChanges
	}
	if current.Enabled && !onlyBackendNameChanged(changed) {
		return Backend{}, ErrVerifiedProbeRequired
	}
	if err := current.CheckCredentialDestination(input.BaseURL, CredentialPreserve); err != nil {
		return Backend{}, err
	}
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	proofMode := ""
	if current.Enabled {
		proofMode = "carry"
	}
	if err := stageBackendRevision(ctx, tx, backendID, expectedRevision, newRevision, input, now, proofMode); err != nil {
		return Backend{}, err
	}
	connectionChanged := current.BaseURL != input.BaseURL ||
		current.ConfiguredProvider != input.ConfiguredProvider ||
		current.EffectiveProvider != input.EffectiveProvider
	if connectionChanged {
		if err := resetHealth(ctx, tx, backendID, current.Enabled, newRevision, now, ReasonConfigurationChanged); err != nil {
			return Backend{}, err
		}
	} else if err := advanceHealthRevision(ctx, tx, backendID, newRevision, now); err != nil {
		return Backend{}, err
	}
	if current.Enabled {
		if err := carryProviderEvidenceRevision(ctx, tx, backendID, current.Revision, newRevision); err != nil {
			return Backend{}, err
		}
		if err := armAndEnableVerifiedBackend(ctx, tx, backendID, newRevision, "carry"); err != nil {
			return Backend{}, err
		}
	}
	var auditReason HealthReasonCode
	if connectionChanged {
		auditReason = ReasonConfigurationChanged
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationUpdate, BackendID: backendID, Revision: newRevision,
		ChangedFields: changed, ReasonCode: auditReason,
	}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "Backend update")
}

func (repository *Repository) Enable(ctx context.Context, backendID string, expectedRevision int64) (Backend, error) {
	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	if current.Enabled {
		return Backend{}, ErrNoChanges
	}
	return Backend{}, ErrVerifiedProbeRequired
}

func (repository *Repository) Disable(ctx context.Context, backendID string, expectedRevision int64) (Backend, error) {
	return repository.setEnabled(ctx, backendID, expectedRevision, false)
}

func (repository *Repository) setEnabled(ctx context.Context, backendID string, expectedRevision int64, enabled bool) (Backend, error) {
	if enabled {
		return Backend{}, ErrVerifiedProbeRequired
	}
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
	fields := UpdateBackendInput{
		Name: current.Name, BaseURL: current.BaseURL, ConfiguredProvider: current.ConfiguredProvider,
		EffectiveProvider: current.EffectiveProvider, ProviderConfidence: current.ProviderConfidence,
	}
	if err := stageBackendRevision(ctx, tx, backendID, expectedRevision, newRevision, fields, now, ""); err != nil {
		return Backend{}, err
	}
	reason := ReasonBackendDisabled
	if enabled {
		reason = ReasonBackendEnabled
	}
	if err := resetHealth(ctx, tx, backendID, enabled, newRevision, now, reason); err != nil {
		return Backend{}, err
	}
	kind := MutationDisable
	if enabled {
		kind = MutationEnable
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: kind, BackendID: backendID, Revision: newRevision,
		ChangedFields: []string{"enabled"}, ReasonCode: reason,
	}); err != nil {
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
	if current.Enabled {
		return Backend{}, ErrVerifiedProbeRequired
	}
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET revision = ?, verified_revision = NULL,
    pending_verified_revision = NULL, pending_verification_mode = NULL, updated_at = ?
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
	if err := resetHealth(ctx, tx, backendID, current.Enabled, newRevision, now, ReasonCredentialChanged); err != nil {
		return Backend{}, err
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationReplaceCredential, BackendID: backendID, Revision: newRevision,
		ChangedFields: []string{"credential"}, ReasonCode: ReasonCredentialChanged,
	}); err != nil {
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
	if current.Enabled {
		return Backend{}, ErrVerifiedProbeRequired
	}
	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET revision = ?, verified_revision = NULL,
    pending_verified_revision = NULL, pending_verification_mode = NULL, updated_at = ?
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
	if err := resetHealth(ctx, tx, backendID, current.Enabled, newRevision, now, ReasonCredentialChanged); err != nil {
		return Backend{}, err
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationClearCredential, BackendID: backendID, Revision: newRevision,
		ChangedFields: []string{"credential"}, ReasonCode: ReasonCredentialChanged,
	}); err != nil {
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
UPDATE backends SET enabled = 0, revision = ?, verified_revision = NULL,
    pending_verified_revision = NULL, pending_verification_mode = NULL,
    updated_at = ?, archived_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`, newRevision, now, now, backendID, expectedRevision)
	if err != nil {
		return fmt.Errorf("archive Backend: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM physical_models WHERE backend_id = ?`, backendID); err != nil {
		return fmt.Errorf("remove archived backend models: %w", err)
	}
	if err := resetHealth(ctx, tx, backendID, false, newRevision, now, ReasonBackendArchived); err != nil {
		return err
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationArchive, BackendID: backendID, Revision: newRevision,
		ChangedFields: []string{"enabled", "archived_at"}, ReasonCode: ReasonBackendArchived,
	}); err != nil {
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
	if err := repository.appendBuiltInAudit(ctx, tx, mutation); err != nil {
		return err
	}
	if repository.hook == nil {
		return nil
	}
	mutation.ChangedFields = append([]string(nil), mutation.ChangedFields...)
	if err := repository.hook.WithinCatalogTransaction(ctx, tx, mutation); err != nil {
		return fmt.Errorf("catalog mutation hook: %w", err)
	}
	return nil
}

func (repository *Repository) appendBuiltInAudit(ctx context.Context, tx *sql.Tx, mutation Mutation) error {
	eventType, err := mutationEventType(mutation.Kind)
	if err != nil {
		return err
	}
	if strings.TrimSpace(mutation.BackendID) == "" || mutation.Revision < 1 {
		return fmt.Errorf("%w: incomplete catalog audit mutation", ErrInvalidInput)
	}
	fields := append([]string(nil), mutation.ChangedFields...)
	for _, field := range fields {
		if !validMutationField(field) {
			return fmt.Errorf("%w: unsupported catalog audit field", ErrInvalidInput)
		}
	}
	if mutation.ReasonCode != "" && !validReasonCode(mutation.ReasonCode) {
		return fmt.Errorf("%w: unsupported catalog audit reason", ErrInvalidInput)
	}
	metadata := auditMetadataFromContext(ctx)
	details, err := json.Marshal(struct {
		Kind          MutationKind     `json:"kind"`
		Revision      int64            `json:"revision"`
		ChangedFields []string         `json:"changed_fields"`
		ReasonCode    HealthReasonCode `json:"reason_code,omitempty"`
	}{
		Kind: mutation.Kind, Revision: mutation.Revision,
		ChangedFields: fields, ReasonCode: mutation.ReasonCode,
	})
	if err != nil {
		return fmt.Errorf("encode catalog audit details: %w", err)
	}
	var actor any
	if metadata.ActorAdminID != "" {
		actor = metadata.ActorAdminID
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO audit_logs (
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, ?, 'success', 'backend', ?, ?, ?, ?, ?)`,
		actor, eventType, mutation.BackendID, metadata.RequestID, metadata.RemoteAddr,
		string(details), repository.now().UTC().UnixMilli())
	if err != nil {
		return fmt.Errorf("append catalog audit event: %w", err)
	}
	return nil
}

func mutationEventType(kind MutationKind) (string, error) {
	switch kind {
	case MutationCreate,
		MutationUpdate,
		MutationEnable,
		MutationDisable,
		MutationReplaceCredential,
		MutationClearCredential,
		MutationArchive,
		MutationReconcileModels,
		MutationCreateVerified,
		MutationUpdateVerified,
		MutationUpdateToDisabled:
		return "backend." + string(kind), nil
	default:
		return "", fmt.Errorf("%w: unsupported catalog mutation kind", ErrInvalidInput)
	}
}

func validMutationField(field string) bool {
	switch field {
	case "name", "base_url", "configured_provider", "effective_provider",
		"provider_confidence", "enabled", "credential", "archived_at",
		"models", "health", "provider_evidence":
		return true
	default:
		return false
	}
}

const backendSelect = `
SELECT
	    b.id, b.name, b.base_url, b.configured_provider,
	    COALESCE(b.effective_provider, ''), COALESCE(b.provider_confidence, ''),
	    b.enabled, b.revision, COALESCE(b.verified_revision, 0),
	    b.created_at, b.updated_at, b.archived_at,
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
		&backend.Revision, &backend.VerifiedRevision,
		&backend.CreatedAt, &backend.UpdatedAt, &archived,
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

func advanceHealthRevision(ctx context.Context, tx *sql.Tx, backendID string, revision, now int64) error {
	result, err := tx.ExecContext(ctx, `
UPDATE backend_health SET
    backend_revision = ?, state_version = state_version + 1,
    updated_at = MAX(updated_at, ?)
WHERE backend_id = ?`, revision, now, backendID)
	if err != nil {
		return fmt.Errorf("advance Backend health revision: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return fmt.Errorf("advance Backend health revision: %w", err)
	}
	return nil
}

func stageBackendRevision(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	expectedRevision int64,
	newRevision int64,
	input UpdateBackendInput,
	now int64,
	proofMode string,
) error {
	if proofMode != "" && proofMode != "probe" && proofMode != "carry" {
		return fmt.Errorf("%w: unsupported staged proof mode", ErrInvalidInput)
	}
	var pendingMode any
	if proofMode != "" {
		pendingMode = proofMode
	}
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET
    name = ?, base_url = ?, configured_provider = ?, effective_provider = ?,
    provider_confidence = ?, enabled = 0, revision = ?,
    verified_revision = NULL, pending_verified_revision = NULL,
    pending_verification_mode = ?, updated_at = ?
WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		input.Name, input.BaseURL, input.ConfiguredProvider, nullableProvider(input.EffectiveProvider),
		nullableConfidence(input.ProviderConfidence), newRevision, pendingMode, now, backendID, expectedRevision)
	if err != nil {
		return mapCatalogWriteError("stage Backend revision", err)
	}
	if err := requireOneRow(result); err != nil {
		return err
	}
	return nil
}

func armAndEnableVerifiedBackend(ctx context.Context, tx *sql.Tx, backendID string, revision int64, mode string) error {
	if mode != "probe" && mode != "carry" {
		return fmt.Errorf("%w: unsupported verified proof mode", ErrInvalidInput)
	}
	armed, err := tx.ExecContext(ctx, `
UPDATE backends SET pending_verified_revision = ?
WHERE id = ? AND revision = ? AND enabled = 0
  AND verified_revision IS NULL AND pending_verified_revision IS NULL
  AND pending_verification_mode = ? AND archived_at IS NULL`,
		revision, backendID, revision, mode)
	if err != nil {
		return fmt.Errorf("arm verified Backend proof: %w", err)
	}
	if err := requireOneRow(armed); err != nil {
		return fmt.Errorf("arm verified Backend proof: %w", err)
	}
	enabled, err := tx.ExecContext(ctx, `
UPDATE backends SET
    enabled = 1, verified_revision = ?, pending_verified_revision = NULL,
    pending_verification_mode = NULL
WHERE id = ? AND revision = ? AND enabled = 0
  AND pending_verified_revision = ? AND archived_at IS NULL`,
		revision, backendID, revision, revision)
	if err != nil {
		return fmt.Errorf("finalize verified Backend proof: %w", err)
	}
	if err := requireOneRow(enabled); err != nil {
		return fmt.Errorf("finalize verified Backend proof: %w", err)
	}
	return nil
}

func enterProbeVerificationMode(ctx context.Context, tx *sql.Tx, backendID string, revision int64) error {
	result, err := tx.ExecContext(ctx, `
UPDATE backends SET pending_verification_mode = 'probe'
WHERE id = ? AND revision = ? AND enabled = 0
  AND verified_revision IS NULL AND pending_verified_revision IS NULL
  AND pending_verification_mode IS NULL AND archived_at IS NULL`, backendID, revision)
	if err != nil {
		return fmt.Errorf("enter Backend probe verification mode: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return fmt.Errorf("enter Backend probe verification mode: %w", err)
	}
	return nil
}

func validateBackendFields(name, baseURL string, configured, effective Provider, confidence ProviderConfidence, enabled bool) error {
	if name == "" || name != strings.TrimSpace(name) || len(name) > 128 {
		return fmt.Errorf("%w: Backend name must contain 1-128 bytes without surrounding whitespace", ErrInvalidInput)
	}
	if baseURL == "" || baseURL != strings.TrimSpace(baseURL) || len(baseURL) > 2048 {
		return fmt.Errorf("%w: canonical Backend URL must contain 1-2048 bytes", ErrInvalidInput)
	}
	canonical, err := upstreamhttp.CanonicalizeBaseURL(baseURL)
	if err != nil || canonical != baseURL {
		return fmt.Errorf("%w: Backend URL must already be canonical", ErrInvalidInput)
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
	if enabled && (effective == "" || confidence == "") {
		return fmt.Errorf("%w: enabled Backend requires an effective provider and confidence", ErrVerifiedProbeRequired)
	}
	return nil
}

func validConfiguredProvider(provider Provider) bool {
	return provider == ProviderAuto || validEffectiveProvider(provider)
}

func validEffectiveProvider(provider Provider) bool {
	return provider == ProviderLlamaCPP || provider == ProviderVLLM || provider == ProviderSGLang || provider == ProviderGenericOpenAI || provider == ProviderLMStudio || provider == ProviderOllama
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

func onlyBackendNameChanged(changed []string) bool {
	return len(changed) == 1 && changed[0] == "name"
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
