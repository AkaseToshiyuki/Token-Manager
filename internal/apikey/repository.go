package apikey

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	maximumAPIKeys     = 1_000
	maximumModelGrants = 1_000
	maximumIDLength    = 128
)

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

type Repository struct {
	db        *sql.DB
	codec     *Codec
	encrypter *EnvelopeCipher
	now       func() time.Time
	newID     func() (string, error)
}

func NewRepository(db *sql.DB, masterKey []byte, options ...Option) (*Repository, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: database must not be nil", ErrInvalidInput)
	}
	codec, err := NewCodec(masterKey, nil)
	if err != nil {
		return nil, err
	}
	encrypter, err := NewEnvelopeCipher(masterKey, nil)
	if err != nil {
		return nil, err
	}
	repository := &Repository{
		db: db, codec: codec, encrypter: encrypter,
		now: time.Now, newID: randomID,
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

func (repository *Repository) Create(ctx context.Context, input CreateInput) (Issued, error) {
	now := repository.now().UTC().UnixMilli()
	normalized, err := normalizeInput(input)
	if err != nil {
		return Issued{}, err
	}
	if now < 0 || normalized.ExpiresAt != nil && *normalized.ExpiresAt < now {
		return Issued{}, fmt.Errorf("%w: API Key expiry precedes creation", ErrInvalidInput)
	}
	apiKeyID, err := repository.generateID("API Key")
	if err != nil {
		return Issued{}, err
	}
	credentialID, err := repository.generateID("API Key credential")
	if err != nil {
		return Issued{}, err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Issued{}, fmt.Errorf("begin API Key creation: %w", err)
	}
	defer tx.Rollback()
	settings, err := readPrefixSettings(ctx, tx)
	if err != nil {
		return Issued{}, err
	}
	generated, err := repository.codec.Generate(settings.Prefix)
	if err != nil {
		return Issued{}, err
	}
	defer clear(generated.Digest[:])
	keepRaw := false
	defer func() {
		if !keepRaw {
			Clear(generated.Raw)
		}
	}()
	envelope, err := repository.encrypter.Seal(apiKeyID, credentialID, generated.PublicID, generated.Raw)
	if err != nil {
		return Issued{}, fmt.Errorf("seal API Key: %w", err)
	}

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys WHERE status = 'active'`).Scan(&count); err != nil {
		return Issued{}, fmt.Errorf("count active API Keys: %w", err)
	}
	if count >= maximumAPIKeys {
		return Issued{}, ErrConflict
	}
	if err := validateGrantReferences(ctx, tx, normalized.ModelGrants); err != nil {
		return Issued{}, err
	}
	if err := insertAPIKey(ctx, tx, apiKeyID, generated.PublicID, settings.Prefix, normalized, now); err != nil {
		return Issued{}, err
	}
	if err := insertCredential(ctx, tx, credentialID, apiKeyID, generated.Digest, envelope, now); err != nil {
		return Issued{}, err
	}
	if err := replacePermissions(ctx, tx, apiKeyID, normalized.Scopes, normalized.ModelGrants); err != nil {
		return Issued{}, err
	}
	if err := repository.bindDefaultPrice(ctx, tx, apiKeyID, now); err != nil {
		return Issued{}, err
	}
	if err := appendAudit(ctx, tx, apiKeyID, credentialID, "create", 1,
		[]string{"name", "priority", "scopes", "model_grants", "expires_at", "limits", "credential"}, now); err != nil {
		return Issued{}, err
	}
	created, _, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Issued{}, err
	}
	if err := tx.Commit(); err != nil {
		return Issued{}, fmt.Errorf("commit API Key creation: %w", err)
	}
	keepRaw = true
	return Issued{Resource: created, Raw: generated.Raw}, nil
}

func (repository *Repository) Get(ctx context.Context, apiKeyID string) (Resource, error) {
	if err := validateID(apiKeyID); err != nil {
		return Resource{}, err
	}
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Resource{}, fmt.Errorf("begin API Key read: %w", err)
	}
	defer tx.Rollback()
	resource, _, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Resource{}, err
	}
	if err := tx.Commit(); err != nil {
		return Resource{}, fmt.Errorf("commit API Key read: %w", err)
	}
	return resource, nil
}

func (repository *Repository) List(ctx context.Context) ([]Resource, error) {
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin API Key list: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, apiKeySelect+`
WHERE status = 'active'
ORDER BY name COLLATE NOCASE, id
LIMIT ?`, maximumAPIKeys+1)
	if err != nil {
		return nil, fmt.Errorf("list API Keys: %w", err)
	}
	resources := make([]Resource, 0)

	for rows.Next() {
		resource, _, err := scanAPIKey(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		resources = append(resources, resource)

	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate API Keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close API Key list: %w", err)
	}
	if len(resources) > maximumAPIKeys {
		return nil, fmt.Errorf("%w: active API Key limit exceeded", ErrConflict)
	}
	for index := range resources {
		if err := populateResourcePermissions(ctx, tx, &resources[index]); err != nil {
			return nil, err
		}

	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit API Key list: %w", err)
	}
	return resources, nil
}

func (repository *Repository) Update(ctx context.Context, apiKeyID string, expectedRevision int64, input UpdateInput) (Resource, error) {
	if err := validateMutationIdentity(apiKeyID, expectedRevision); err != nil {
		return Resource{}, err
	}
	normalized, err := normalizeInput(input)
	if err != nil {
		return Resource{}, err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Resource{}, fmt.Errorf("begin API Key update: %w", err)
	}
	defer tx.Rollback()
	current, _, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Resource{}, err
	}
	if current.Revision != expectedRevision {
		return Resource{}, ErrRevisionConflict
	}
	if normalized.ExpiresAt != nil && *normalized.ExpiresAt < current.CreatedAt {
		return Resource{}, fmt.Errorf("%w: API Key expiry precedes creation", ErrInvalidInput)
	}
	if err := validateGrantReferences(ctx, tx, normalized.ModelGrants); err != nil {
		return Resource{}, err
	}
	changed := changedFields(current, normalized)
	if len(changed) == 0 {
		return Resource{}, ErrNoChanges
	}
	now := repository.now().UTC().UnixMilli()
	if now < current.CreatedAt {
		return Resource{}, fmt.Errorf("%w: API Key time precedes creation", ErrInvalidInput)
	}
	newRevision := expectedRevision + 1
	result, err := tx.ExecContext(ctx, `
UPDATE api_keys SET
    name = ?, priority = ?, expires_at = ?, max_concurrency = ?,
    requests_per_minute = ?, tokens_per_minute = ?, daily_token_limit = ?,
    monthly_token_limit = ?, revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND status = 'active'`,
		normalized.Name, normalized.Priority, nullableInt64(normalized.ExpiresAt),
		nullableInt64(normalized.Limits.MaxConcurrency), nullableInt64(normalized.Limits.RequestsPerMinute),
		nullableInt64(normalized.Limits.TokensPerMinute), nullableInt64(normalized.Limits.DailyTokenLimit),
		nullableInt64(normalized.Limits.MonthlyTokenLimit), newRevision, now, apiKeyID, expectedRevision)
	if err != nil {
		return Resource{}, mapWriteError("update API Key", err)
	}
	if err := requireOneRow(result); err != nil {
		return Resource{}, err
	}
	if contains(changed, "scopes") || contains(changed, "model_grants") {
		if err := replacePermissions(ctx, tx, apiKeyID, normalized.Scopes, normalized.ModelGrants); err != nil {
			return Resource{}, err
		}
	}
	if err := appendAudit(ctx, tx, apiKeyID, "", "update", newRevision, changed, now); err != nil {
		return Resource{}, err
	}
	updated, _, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Resource{}, err
	}
	if err := tx.Commit(); err != nil {
		return Resource{}, fmt.Errorf("commit API Key update: %w", err)
	}
	return updated, nil
}

func (repository *Repository) Rotate(ctx context.Context, apiKeyID string, expectedRevision int64, overlapSeconds int64) (Issued, error) {
	if err := validateMutationIdentity(apiKeyID, expectedRevision); err != nil || overlapSeconds < 0 || overlapSeconds > 86_400 {
		if err != nil {
			return Issued{}, err
		}
		return Issued{}, fmt.Errorf("%w: overlap_seconds must be between 0 and 86400", ErrInvalidInput)
	}
	current, publicID, err := resourceByID(ctx, repository.db, apiKeyID, true)
	if err != nil {
		return Issued{}, err
	}
	if current.Revision != expectedRevision {
		return Issued{}, ErrRevisionConflict
	}
	credentialID, err := repository.generateID("API Key credential")
	if err != nil {
		return Issued{}, err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Issued{}, fmt.Errorf("begin API Key rotation: %w", err)
	}
	defer tx.Rollback()
	settings, err := readPrefixSettings(ctx, tx)
	if err != nil {
		return Issued{}, err
	}
	generated, err := repository.codec.GenerateForPublicID(publicID, settings.Prefix)
	if err != nil {
		return Issued{}, err
	}
	defer clear(generated.Digest[:])
	keepRaw := false
	defer func() {
		if !keepRaw {
			Clear(generated.Raw)
		}
	}()
	envelope, err := repository.encrypter.Seal(apiKeyID, credentialID, publicID, generated.Raw)
	if err != nil {
		return Issued{}, fmt.Errorf("seal rotated API Key: %w", err)
	}

	locked, lockedPublicID, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Issued{}, err
	}
	if locked.Revision != expectedRevision || lockedPublicID != publicID {
		return Issued{}, ErrRevisionConflict
	}
	now := repository.now().UTC().UnixMilli()
	if now < locked.CreatedAt {
		return Issued{}, fmt.Errorf("%w: API Key time precedes creation", ErrInvalidInput)
	}
	overlapDeadline := now + overlapSeconds*1_000
	if overlapDeadline < now {
		return Issued{}, fmt.Errorf("%w: overlap deadline overflow", ErrInvalidInput)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE api_key_credentials
SET valid_until = ?
WHERE api_key_id = ? AND revoked_at IS NULL AND valid_until IS NOT NULL AND valid_until > ?`,
		now, apiKeyID, now); err != nil {
		return Issued{}, fmt.Errorf("expire older API Key credentials: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
UPDATE api_key_credentials SET valid_until = ?
WHERE api_key_id = ? AND revoked_at IS NULL AND valid_until IS NULL`, overlapDeadline, apiKeyID)
	if err != nil {
		return Issued{}, fmt.Errorf("overlap current API Key credential: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return Issued{}, ErrEnvelope
	}
	if err := insertCredential(ctx, tx, credentialID, apiKeyID, generated.Digest, envelope, now); err != nil {
		return Issued{}, err
	}
	newRevision := expectedRevision + 1
	result, err = tx.ExecContext(ctx, `
UPDATE api_keys SET issued_prefix=?, revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND status = 'active'`, settings.Prefix, newRevision, now, apiKeyID, expectedRevision)
	if err != nil {
		return Issued{}, fmt.Errorf("advance rotated API Key revision: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return Issued{}, err
	}
	if err := appendAudit(ctx, tx, apiKeyID, credentialID, "rotate", newRevision, []string{"credential"}, now); err != nil {
		return Issued{}, err
	}
	rotated, _, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Issued{}, err
	}
	if err := tx.Commit(); err != nil {
		return Issued{}, fmt.Errorf("commit API Key rotation: %w", err)
	}
	keepRaw = true
	return Issued{Resource: rotated, Raw: generated.Raw}, nil
}

func (repository *Repository) Reveal(ctx context.Context, apiKeyID string) (Issued, error) {
	if err := validateID(apiKeyID); err != nil {
		return Issued{}, err
	}
	if auditMetadataFromContext(ctx).ActorAdminID == "" {
		return Issued{}, ErrRevealForbidden
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Issued{}, fmt.Errorf("begin API Key reveal: %w", err)
	}
	defer tx.Rollback()
	resource, publicID, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return Issued{}, err
	}
	credential, err := currentCredential(ctx, tx, apiKeyID)
	if err != nil {
		return Issued{}, err
	}
	raw, err := repository.encrypter.Open(apiKeyID, credential.ID, publicID, credential.Envelope)
	if err != nil {
		return Issued{}, err
	}
	keepRaw := false
	defer func() {
		if !keepRaw {
			Clear(raw)
		}
	}()
	parsedPublicID, digest, err := repository.codec.Digest(raw)
	if err != nil || parsedPublicID != publicID || subtle.ConstantTimeCompare(digest[:], credential.Digest[:]) != 1 {
		clear(digest[:])
		return Issued{}, ErrEnvelope
	}
	clear(digest[:])
	now := repository.now().UTC().UnixMilli()
	if now < resource.CreatedAt {
		return Issued{}, fmt.Errorf("%w: API Key time precedes creation", ErrInvalidInput)
	}
	if err := appendAudit(ctx, tx, apiKeyID, credential.ID, "reveal", resource.Revision, nil, now); err != nil {
		return Issued{}, err
	}
	if err := tx.Commit(); err != nil {
		return Issued{}, fmt.Errorf("commit API Key reveal audit: %w", err)
	}
	keepRaw = true
	return Issued{Resource: resource, Raw: raw}, nil
}

func (repository *Repository) Revoke(ctx context.Context, apiKeyID string, expectedRevision int64) error {
	if err := validateMutationIdentity(apiKeyID, expectedRevision); err != nil {
		return err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin API Key revocation: %w", err)
	}
	defer tx.Rollback()
	current, _, err := resourceByID(ctx, tx, apiKeyID, true)
	if err != nil {
		return err
	}
	if current.Revision != expectedRevision {
		return ErrRevisionConflict
	}
	now := repository.now().UTC().UnixMilli()
	if now < current.CreatedAt {
		return fmt.Errorf("%w: API Key time precedes creation", ErrInvalidInput)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE api_key_credentials SET
    valid_until = CASE WHEN valid_until IS NULL OR valid_until > ? THEN ? ELSE valid_until END,
    revoked_at = COALESCE(revoked_at, ?)
WHERE api_key_id = ?`, now, now, now, apiKeyID); err != nil {
		return fmt.Errorf("revoke API Key credentials: %w", err)
	}
	newRevision := expectedRevision + 1
	result, err := tx.ExecContext(ctx, `
UPDATE api_keys SET status = 'revoked', revoked_at = ?, revision = ?, updated_at = ?
WHERE id = ? AND revision = ? AND status = 'active'`, now, newRevision, now, apiKeyID, expectedRevision)
	if err != nil {
		return fmt.Errorf("revoke API Key: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return err
	}
	if err := appendAudit(ctx, tx, apiKeyID, "", "revoke", newRevision, []string{"status", "credential"}, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit API Key revocation: %w", err)
	}
	return nil
}

func (repository *Repository) Authenticate(ctx context.Context, raw []byte) (Principal, error) {
	publicID, presentedDigest, err := repository.codec.Digest(raw)
	if err != nil {
		return Principal{}, ErrInvalidAPIKey
	}
	defer clear(presentedDigest[:])
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		clear(presentedDigest[:])
		return Principal{}, fmt.Errorf("begin API Key authentication: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT
    k.id, k.revision, k.priority,
    k.max_concurrency, k.requests_per_minute, k.tokens_per_minute,
    k.daily_token_limit, k.monthly_token_limit,
    c.secret_digest, COALESCE((SELECT group_id FROM api_key_group_members WHERE api_key_id=k.id),''),
    k.paused
FROM api_keys AS k
JOIN api_key_credentials AS c ON c.api_key_id = k.id
WHERE k.public_id = ?
  AND k.status = 'active'
  AND (k.expires_at IS NULL OR ? < k.expires_at)
  AND c.valid_from <= ?
  AND c.revoked_at IS NULL
  AND (c.valid_until IS NULL OR ? < c.valid_until)
ORDER BY c.valid_from DESC, c.id DESC
LIMIT 3`, publicID, now, now, now)
	if err != nil {
		return Principal{}, fmt.Errorf("query API Key authentication candidates: %w", err)
	}
	type candidate struct {
		principal Principal
		digest    [32]byte
		paused    bool
	}
	candidates := make([]candidate, 0, 2)
	for rows.Next() {
		var item candidate
		var digest []byte
		var maxConcurrency, rpm, tpm, daily, monthly sql.NullInt64
		var paused bool
		if err := rows.Scan(
			&item.principal.APIKeyID, &item.principal.Revision, &item.principal.Priority,
			&maxConcurrency, &rpm, &tpm, &daily, &monthly, &digest, &item.principal.GroupID,
			&paused,
		); err != nil {
			rows.Close()
			return Principal{}, fmt.Errorf("scan API Key authentication candidate: %w", err)
		}
		item.paused = paused
		if len(digest) != len(item.digest) {
			rows.Close()
			return Principal{}, ErrEnvelope
		}
		copy(item.digest[:], digest)
		clear(digest)
		item.principal.Limits = limitsFromNulls(maxConcurrency, rpm, tpm, daily, monthly)
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Principal{}, fmt.Errorf("iterate API Key authentication candidates: %w", err)
	}
	if err := rows.Close(); err != nil {
		return Principal{}, fmt.Errorf("close API Key authentication candidates: %w", err)
	}
	if len(candidates) > 2 {
		return Principal{}, ErrEnvelope
	}
	var comparisonDigests [2][32]byte
	for index := range candidates {
		comparisonDigests[index] = candidates[index].digest
	}
	matched := -1
	for index := range comparisonDigests {
		if subtle.ConstantTimeCompare(presentedDigest[:], comparisonDigests[index][:]) == 1 && index < len(candidates) {
			matched = index
		}
	}
	clear(presentedDigest[:])
	clear(comparisonDigests[0][:])
	clear(comparisonDigests[1][:])
	for index := range candidates {
		clear(candidates[index].digest[:])
	}
	if matched < 0 {
		return Principal{}, ErrInvalidAPIKey
	}
	// 暂停 Key 的凭据本身有效：在加载 scopes/grants 前直接拒绝（不计量、
	// 不排队），由推理面映射为 403，与未知/撤销 Key 的 401 区分。
	if candidates[matched].paused {
		return Principal{}, ErrKeyPaused
	}
	principal := candidates[matched].principal
	principal.Scopes, err = scopesForKey(ctx, tx, principal.APIKeyID)
	if err != nil {
		return Principal{}, err
	}
	principal.ModelGrants, err = grantsForKey(ctx, tx, principal.APIKeyID)
	if err != nil {
		return Principal{}, err
	}
	principal.AuthenticatedAt = now
	if err := tx.Commit(); err != nil {
		return Principal{}, fmt.Errorf("commit API Key authentication snapshot: %w", err)
	}
	return principal, nil
}

type keyRecordScanner interface {
	Scan(...any) error
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const apiKeySelect = `
SELECT
    id, name, public_id, priority, status, expires_at,
    max_concurrency, requests_per_minute, tokens_per_minute,
    daily_token_limit, monthly_token_limit,
    revision, created_at, updated_at, revoked_at, paused,issued_prefix
FROM api_keys
`

func resourceByID(ctx context.Context, query rowQuerier, apiKeyID string, activeOnly bool) (Resource, string, error) {
	statement := apiKeySelect + `WHERE id = ?`
	if activeOnly {
		statement += ` AND status = 'active'`
	}
	resource, publicID, err := scanAPIKey(query.QueryRowContext(ctx, statement, apiKeyID))
	if errors.Is(err, sql.ErrNoRows) {
		return Resource{}, "", ErrNotFound
	}
	if err != nil {
		return Resource{}, "", err
	}
	if err := populateResourcePermissions(ctx, query, &resource); err != nil {
		return Resource{}, "", err
	}
	return resource, publicID, nil
}

func scanAPIKey(scanner keyRecordScanner) (Resource, string, error) {
	var resource Resource
	var publicID, issuedPrefix string
	var expiresAt, maxConcurrency, rpm, tpm, daily, monthly, revokedAt sql.NullInt64
	if err := scanner.Scan(
		&resource.ID, &resource.Name, &publicID, &resource.Priority, &resource.Status, &expiresAt,
		&maxConcurrency, &rpm, &tpm, &daily, &monthly,
		&resource.Revision, &resource.CreatedAt, &resource.UpdatedAt, &revokedAt, &resource.Paused, &issuedPrefix,
	); err != nil {
		return Resource{}, "", err
	}
	display, err := DisplayPrefix(publicID, issuedPrefix)
	if err != nil {
		return Resource{}, "", ErrEnvelope
	}
	resource.Prefix = display
	resource.ExpiresAt = pointerFromNull(expiresAt)
	resource.Limits = limitsFromNulls(maxConcurrency, rpm, tpm, daily, monthly)
	resource.RevokedAt = pointerFromNull(revokedAt)
	return resource, publicID, nil
}

func populateResourcePermissions(ctx context.Context, query rowQuerier, resource *Resource) error {
	var err error
	resource.Scopes, err = scopesForKey(ctx, query, resource.ID)
	if err != nil {
		return err
	}
	resource.ModelGrants, err = grantsForKey(ctx, query, resource.ID)
	return err
}

func scopesForKey(ctx context.Context, query rowQuerier, apiKeyID string) ([]Scope, error) {
	rows, err := query.QueryContext(ctx, `
SELECT scope FROM api_key_scopes WHERE api_key_id = ? ORDER BY scope`, apiKeyID)
	if err != nil {
		return nil, fmt.Errorf("list API Key scopes: %w", err)
	}
	defer rows.Close()
	result := make([]Scope, 0, 2)
	for rows.Next() {
		var scope Scope
		if err := rows.Scan(&scope); err != nil {
			return nil, fmt.Errorf("scan API Key scope: %w", err)
		}
		result = append(result, scope)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate API Key scopes: %w", err)
	}
	return result, nil
}

func grantsForKey(ctx context.Context, query rowQuerier, apiKeyID string) ([]string, error) {
	rows, err := query.QueryContext(ctx, `
SELECT logical_model_id FROM api_key_model_grants
WHERE api_key_id = ? ORDER BY logical_model_id COLLATE BINARY`, apiKeyID)
	if err != nil {
		return nil, fmt.Errorf("list API Key model grants: %w", err)
	}
	defer rows.Close()
	result := make([]string, 0)
	for rows.Next() {
		var modelID string
		if err := rows.Scan(&modelID); err != nil {
			return nil, fmt.Errorf("scan API Key model grant: %w", err)
		}
		result = append(result, modelID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate API Key model grants: %w", err)
	}
	return result, nil
}

type credentialRecord struct {
	ID       string
	Digest   [32]byte
	Envelope Envelope
}

func currentCredential(ctx context.Context, tx *sql.Tx, apiKeyID string) (credentialRecord, error) {
	var result credentialRecord
	var digest []byte
	err := tx.QueryRowContext(ctx, `
SELECT id, secret_digest, key_id, envelope_version, algorithm, nonce, ciphertext,(SELECT issued_prefix FROM api_keys WHERE id=api_key_id)
FROM api_key_credentials
WHERE api_key_id = ? AND valid_until IS NULL AND revoked_at IS NULL`, apiKeyID).Scan(
		&result.ID, &digest, &result.Envelope.KeyID, &result.Envelope.Version,
		&result.Envelope.Algorithm, &result.Envelope.Nonce, &result.Envelope.Ciphertext, &result.Envelope.Prefix,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return credentialRecord{}, ErrEnvelope
	}
	if err != nil {
		return credentialRecord{}, fmt.Errorf("read current API Key credential: %w", err)
	}
	if len(digest) != len(result.Digest) {
		clear(digest)
		return credentialRecord{}, ErrEnvelope
	}
	copy(result.Digest[:], digest)
	clear(digest)
	return result, nil
}

// Keep creation and the first assignment atomic, in the same order as billing.ListPlans.
func (repository *Repository) bindDefaultPrice(ctx context.Context, tx *sql.Tx, key string, now int64) error {
	var version string
	err := tx.QueryRowContext(ctx, `SELECT v.id FROM pricing_plans p JOIN pricing_versions v ON v.plan_id=p.id
 WHERE p.status='active' ORDER BY p.name COLLATE BINARY,p.id,v.version DESC LIMIT 1`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("select default price: %w", err)
	}
	id, err := repository.generateID("price assignment")
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO price_assignments(id,api_key_id,pricing_version_id,valid_from,created_at)
 VALUES(?,?,?,?,?)`, id, key, version, now, now); err != nil {
		return fmt.Errorf("assign default price: %w", err)
	}
	metadata := auditMetadataFromContext(ctx)
	_, err = tx.ExecContext(ctx, `INSERT INTO audit_logs(actor_admin_id,event_type,outcome,resource_type,resource_id,request_id,remote_addr,details_json,created_at)
 VALUES(NULLIF(?,''),'pricing_assignment.set','success','api_key',?,?,?,json_object('assignment_id',?,'pricing_version_id',?,'effective_at',?,'automatic',1),?)`,
		metadata.ActorAdminID, key, metadata.RequestID, metadata.RemoteAddr, id, version, now, now)
	if err != nil {
		return fmt.Errorf("audit default price: %w", err)
	}
	return nil
}

func insertAPIKey(ctx context.Context, tx *sql.Tx, apiKeyID, publicID, prefix string, input CreateInput, now int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO api_keys (
    id, name, public_id, priority, status, expires_at,
    max_concurrency, requests_per_minute, tokens_per_minute,
    daily_token_limit, monthly_token_limit,
    revision, created_at, updated_at,issued_prefix
) VALUES (?, ?, ?, ?, 'active', ?, ?, ?, ?, ?, ?, 1, ?, ?,?)`,
		apiKeyID, input.Name, publicID, input.Priority, nullableInt64(input.ExpiresAt),
		nullableInt64(input.Limits.MaxConcurrency), nullableInt64(input.Limits.RequestsPerMinute),
		nullableInt64(input.Limits.TokensPerMinute), nullableInt64(input.Limits.DailyTokenLimit),
		nullableInt64(input.Limits.MonthlyTokenLimit), now, now, prefix)
	if err != nil {
		return mapWriteError("create API Key", err)
	}
	return nil
}

func insertCredential(
	ctx context.Context,
	tx *sql.Tx,
	credentialID, apiKeyID string,
	digest [32]byte,
	envelope Envelope,
	now int64,
) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO api_key_credentials (
    id, api_key_id, secret_digest, key_id, envelope_version, algorithm,
    nonce, ciphertext, valid_from, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		credentialID, apiKeyID, digest[:], envelope.KeyID, envelope.Version,
		envelope.Algorithm, envelope.Nonce, envelope.Ciphertext, now, now)
	clear(digest[:])
	if err != nil {
		return mapWriteError("create API Key credential", err)
	}
	return nil
}

func replacePermissions(ctx context.Context, tx *sql.Tx, apiKeyID string, scopes []Scope, grants []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM api_key_scopes WHERE api_key_id = ?`, apiKeyID); err != nil {
		return fmt.Errorf("replace API Key scopes: %w", err)
	}
	for _, scope := range scopes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO api_key_scopes(api_key_id, scope) VALUES (?, ?)`, apiKeyID, scope); err != nil {
			return fmt.Errorf("insert API Key scope: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM api_key_model_grants WHERE api_key_id = ?`, apiKeyID); err != nil {
		return fmt.Errorf("replace API Key model grants: %w", err)
	}
	for _, modelID := range grants {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO api_key_model_grants(api_key_id, logical_model_id) VALUES (?, ?)`, apiKeyID, modelID); err != nil {
			return fmt.Errorf("insert API Key model grant: %w", err)
		}
	}
	return nil
}

func validateGrantReferences(ctx context.Context, tx *sql.Tx, grants []string) error {
	for _, modelID := range grants {
		var exists int
		if err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM logical_models WHERE id = ? AND archived_at IS NULL)`, modelID).Scan(&exists); err != nil {
			return fmt.Errorf("validate API Key model grant: %w", err)
		}
		if exists != 1 {
			return fmt.Errorf("%w: model grant references an unavailable LogicalModel", ErrInvalidInput)
		}
	}
	return nil
}

func normalizeInput(input CreateInput) (CreateInput, error) {
	if len(input.Name) < 1 || len(input.Name) > 128 || input.Name != strings.TrimSpace(input.Name) {
		return CreateInput{}, fmt.Errorf("%w: API Key name is invalid", ErrInvalidInput)
	}
	for _, character := range []byte(input.Name) {
		if character < 0x20 || character == 0x7f {
			return CreateInput{}, fmt.Errorf("%w: API Key name is invalid", ErrInvalidInput)
		}
	}
	if input.Priority < 0 || input.Priority > 10 {
		return CreateInput{}, fmt.Errorf("%w: priority must be between 0 and 10", ErrInvalidInput)
	}
	if input.ExpiresAt != nil && (*input.ExpiresAt < 0 || *input.ExpiresAt > MaximumExpiryMillis) {
		return CreateInput{}, fmt.Errorf("%w: API Key expiry is outside the supported date range", ErrInvalidInput)
	}
	if err := validateLimits(input.Limits); err != nil {
		return CreateInput{}, err
	}
	scopes := append([]Scope(nil), input.Scopes...)
	if len(scopes) < 1 || len(scopes) > 2 {
		return CreateInput{}, fmt.Errorf("%w: API Key requires at least one scope", ErrInvalidInput)
	}
	sort.Slice(scopes, func(left, right int) bool { return scopes[left] < scopes[right] })
	for index, scope := range scopes {
		if scope != ScopeOpenAI && scope != ScopeClaude || index > 0 && scope == scopes[index-1] {
			return CreateInput{}, fmt.Errorf("%w: API Key scopes are invalid", ErrInvalidInput)
		}
	}
	grants := append([]string(nil), input.ModelGrants...)
	if len(grants) > maximumModelGrants {
		return CreateInput{}, fmt.Errorf("%w: too many API Key model grants", ErrInvalidInput)
	}
	sort.Strings(grants)
	for index, modelID := range grants {
		if err := validateID(modelID); err != nil || index > 0 && modelID == grants[index-1] {
			return CreateInput{}, fmt.Errorf("%w: API Key model grants are invalid", ErrInvalidInput)
		}
	}
	input.Scopes = scopes
	input.ModelGrants = grants
	input.ExpiresAt = clonePointer(input.ExpiresAt)
	input.Limits = cloneLimits(input.Limits)
	return input, nil
}

func validateLimits(limits Limits) error {
	for _, value := range []*int64{
		limits.MaxConcurrency, limits.RequestsPerMinute, limits.TokensPerMinute,
		limits.DailyTokenLimit, limits.MonthlyTokenLimit,
	} {
		if value != nil && (*value <= 0 || *value > MaximumManagementInteger) {
			return fmt.Errorf("%w: API Key limits must be positive safe integers", ErrInvalidInput)
		}
	}
	return nil
}

func changedFields(current Resource, input CreateInput) []string {
	result := make([]string, 0, 6)
	if current.Name != input.Name {
		result = append(result, "name")
	}
	if current.Priority != input.Priority {
		result = append(result, "priority")
	}
	if !equalScopes(current.Scopes, input.Scopes) {
		result = append(result, "scopes")
	}
	if !equalStrings(current.ModelGrants, input.ModelGrants) {
		result = append(result, "model_grants")
	}
	if !equalPointers(current.ExpiresAt, input.ExpiresAt) {
		result = append(result, "expires_at")
	}
	if !equalLimits(current.Limits, input.Limits) {
		result = append(result, "limits")
	}
	return result
}

func validateMutationIdentity(apiKeyID string, revision int64) error {
	if err := validateID(apiKeyID); err != nil || revision < 1 {
		return fmt.Errorf("%w: API Key id and revision are required", ErrInvalidInput)
	}
	return nil
}

func validateID(identifier string) error {
	if identifier == "" || len(identifier) > maximumIDLength || identifier != strings.TrimSpace(identifier) {
		return fmt.Errorf("%w: identifier is invalid", ErrInvalidInput)
	}
	for _, character := range []byte(identifier) {
		if character < 0x21 || character == 0x7f {
			return fmt.Errorf("%w: identifier is invalid", ErrInvalidInput)
		}
	}
	return nil
}

func (repository *Repository) generateID(kind string) (string, error) {
	identifier, err := repository.newID()
	if err != nil {
		return "", fmt.Errorf("generate %s id: %w", kind, err)
	}
	if err := validateID(identifier); err != nil {
		return "", fmt.Errorf("%w: generated %s id is invalid", ErrInvalidInput, kind)
	}
	return identifier, nil
}

func randomID() (string, error) {
	material := make([]byte, 16)
	if _, err := rand.Read(material); err != nil {
		return "", err
	}
	identifier := hex.EncodeToString(material)
	clear(material)
	return identifier, nil
}

func mapWriteError(operation string, err error) error {
	var sqliteError *sqlite.Error
	if errors.As(err, &sqliteError) && sqliteError.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		return errors.Join(ErrConflict, fmt.Errorf("%s: API Key name, public id, credential, or current secret already exists", operation))
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func requireOneRow(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read API Key mutation result: %w", err)
	}
	if affected != 1 {
		return ErrRevisionConflict
	}
	return nil
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func pointerFromNull(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	result := value.Int64
	return &result
}

func limitsFromNulls(maxConcurrency, rpm, tpm, daily, monthly sql.NullInt64) Limits {
	return Limits{
		MaxConcurrency: pointerFromNull(maxConcurrency), RequestsPerMinute: pointerFromNull(rpm),
		TokensPerMinute: pointerFromNull(tpm), DailyTokenLimit: pointerFromNull(daily),
		MonthlyTokenLimit: pointerFromNull(monthly),
	}
}

func clonePointer(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneLimits(value Limits) Limits {
	return Limits{
		MaxConcurrency: clonePointer(value.MaxConcurrency), RequestsPerMinute: clonePointer(value.RequestsPerMinute),
		TokensPerMinute: clonePointer(value.TokensPerMinute), DailyTokenLimit: clonePointer(value.DailyTokenLimit),
		MonthlyTokenLimit: clonePointer(value.MonthlyTokenLimit),
	}
}

func equalPointers(left, right *int64) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

func equalLimits(left, right Limits) bool {
	return equalPointers(left.MaxConcurrency, right.MaxConcurrency) &&
		equalPointers(left.RequestsPerMinute, right.RequestsPerMinute) &&
		equalPointers(left.TokensPerMinute, right.TokensPerMinute) &&
		equalPointers(left.DailyTokenLimit, right.DailyTokenLimit) &&
		equalPointers(left.MonthlyTokenLimit, right.MonthlyTokenLimit)
}

func equalScopes(left, right []Scope) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func (repository *Repository) SetPaused(ctx context.Context, id string, revision int64, paused bool) (Resource, error) {
	if err := validateMutationIdentity(id, revision); err != nil {
		return Resource{}, err
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Resource{}, err
	}
	defer tx.Rollback()
	current, _, err := resourceByID(ctx, tx, id, true)
	if err != nil {
		return Resource{}, err
	}
	if current.Revision != revision {
		return Resource{}, ErrRevisionConflict
	}
	if current.Paused == paused {
		return current, nil
	}
	now := repository.now().UTC().UnixMilli()
	result, err := tx.ExecContext(ctx, `UPDATE api_keys SET paused=?,revision=revision+1,updated_at=? WHERE id=? AND status='active' AND revision=?`, paused, now, id, revision)
	if err != nil {
		return Resource{}, err
	}
	if err := requireOneRow(result); err != nil {
		return Resource{}, err
	}
	current.Revision++
	current.Paused = paused
	current.UpdatedAt = now
	kind := "resume"
	if paused {
		kind = "pause"
	}
	if err := appendAudit(ctx, tx, id, "", kind, current.Revision, []string{"paused"}, now); err != nil {
		return Resource{}, err
	}
	if err := tx.Commit(); err != nil {
		return Resource{}, err
	}
	return current, nil
}

// ListRevoked 返回已撤销 Key 的精简清单（管理面板「清除数据」用）。
// purgeable 表示该 Key 无账单/发票引用且无按设计保留的请求明细，
// 可以安全清除；blockedBy 说明阻塞原因。
func (repository *Repository) ListRevoked(ctx context.Context) ([]RevokedKey, error) {
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin revoked API Key list: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT
    k.id, k.name, k.public_id,k.issued_prefix, k.revoked_at,
    (SELECT COUNT(*) FROM billing_ledger WHERE api_key_id = k.id) +
    (SELECT COUNT(*) FROM invoices WHERE api_key_id = k.id) AS billing_refs,
    (SELECT COUNT(*) FROM logical_requests WHERE api_key_id = k.id) AS request_refs
FROM api_keys AS k
WHERE k.status = 'revoked'
ORDER BY COALESCE(k.revoked_at, k.updated_at) DESC, k.id
LIMIT ?`, maximumAPIKeys+1)
	if err != nil {
		return nil, fmt.Errorf("list revoked API Keys: %w", err)
	}
	defer rows.Close()
	items := make([]RevokedKey, 0)
	for rows.Next() {
		var item RevokedKey
		var publicID, prefix string
		var revokedAt sql.NullInt64
		var billingRefs, requestRefs int
		if err := rows.Scan(&item.ID, &item.Name, &publicID, &prefix, &revokedAt, &billingRefs, &requestRefs); err != nil {
			return nil, fmt.Errorf("scan revoked API Key: %w", err)
		}
		item.Prefix, err = DisplayPrefix(publicID, prefix)
		if err != nil {
			return nil, ErrEnvelope
		}
		if revokedAt.Valid {
			item.RevokedAt = &revokedAt.Int64
		}
		switch {
		case billingRefs > 0:
			item.BlockedBy = "billing"
		case requestRefs > 0:
			item.BlockedBy = "requests"
		default:
			item.Purgeable = true
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate revoked API Keys: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close revoked API Key list: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit revoked API Key list: %w", err)
	}
	return items, nil
}

// Purge 在单事务内清除一个已撤销 Key 在冻结契约内可删除的全部本地数据：
// 额度预算与活跃 hold（即刻释放）、派生用量缓存、未计费用量记录、价格
// 指派、分组关系、scope 与模型授权。api_keys 行、凭据密文与请求明细
// （logical_requests）按「不可变历史」设计保留（0008/0010 删除守卫），
// 撤销状态不可逆不变；清除以 revision 递增 + 审计事件 purge 留痕。
// 账本（billing_ledger）与发票（invoices，items 经由 invoices 引用）
// 存在任一引用时拒绝清除（ErrKeyHasBilling），请求明细存在时同样拒绝
// （ErrKeyHasRequests），避免出现对账缺口。
func (repository *Repository) Purge(ctx context.Context, apiKeyID string) error {
	if apiKeyID == "" {
		return ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin API Key purge: %w", err)
	}
	defer tx.Rollback()
	var revision int64
	var status string
	err = tx.QueryRowContext(ctx,
		`SELECT revision, status FROM api_keys WHERE id = ?`, apiKeyID).Scan(&revision, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load API Key for purge: %w", err)
	}
	if status != "revoked" {
		return ErrNotRevoked
	}
	var billingRefs, requestRefs int
	if err := tx.QueryRowContext(ctx, `
SELECT
    (SELECT COUNT(*) FROM billing_ledger WHERE api_key_id = ?) +
    (SELECT COUNT(*) FROM invoices WHERE api_key_id = ?),
    (SELECT COUNT(*) FROM logical_requests WHERE api_key_id = ?)`,
		apiKeyID, apiKeyID, apiKeyID).Scan(&billingRefs, &requestRefs); err != nil {
		return fmt.Errorf("check API Key purge references: %w", err)
	}
	if billingRefs > 0 {
		return ErrKeyHasBilling
	}
	if requestRefs > 0 {
		return ErrKeyHasRequests
	}
	statements := []string{
		// 活跃 hold 随清除即刻释放；FK 指向 logical_requests，与 Key 无关。
		`DELETE FROM money_holds WHERE api_key_id = ?`,
		`DELETE FROM money_budgets WHERE api_key_id = ?`,
		`DELETE FROM money_month_usage WHERE api_key_id = ?`,
		`DELETE FROM usage_rollups WHERE api_key_id = ?`,
		// 无 ledger 引用已由上方判定保证，此处删除不产生对账缺口。
		`DELETE FROM usage_records WHERE api_key_id = ?`,
		`DELETE FROM price_assignments WHERE api_key_id = ?`,
		`DELETE FROM api_key_group_members WHERE api_key_id = ?`,
		`DELETE FROM api_key_scopes WHERE api_key_id = ?`,
		`DELETE FROM api_key_model_grants WHERE api_key_id = ?`,
	}
	for index, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement, apiKeyID); err != nil {
			return fmt.Errorf("purge API Key data (step %d): %w", index, err)
		}
	}
	now := repository.now().UTC().UnixMilli()
	// api_keys_update_guard 允许 revoked Key 递增 revision（身份与撤销态
	// 不变），作为「已执行清除」的可审计标记。
	result, err := tx.ExecContext(ctx,
		`UPDATE api_keys SET revision = revision + 1, updated_at = ? WHERE id = ? AND status = 'revoked'`,
		now, apiKeyID)
	if err != nil {
		return fmt.Errorf("mark API Key purged: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return err
	}
	if err := appendAudit(ctx, tx, apiKeyID, "", "purge", revision+1, []string{"limits", "status"}, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit API Key purge: %w", err)
	}
	return nil
}

// ActiveKeyNames projects only display names needed by a live dashboard snapshot.
func (repository *Repository) ActiveKeyNames(ctx context.Context, ids []string) (map[string]string, error) {
	return store.LookupNames(ctx, repository.db, `SELECT id,name FROM api_keys WHERE status = 'active' AND id IN (SELECT value FROM json_each(?))`, ids)
}
