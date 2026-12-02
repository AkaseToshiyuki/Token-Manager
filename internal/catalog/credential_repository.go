package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var ErrCredentialDestinationChanged = errors.New("backend destination changed without replacing or clearing the credential")

// CheckCredentialDestination requires explicit authorization to send a bearer to
// a different origin. Both URLs are validated canonical origins at this boundary.
func (current Backend) CheckCredentialDestination(baseURL string, mode CredentialUpdateMode) error {
	if current.Credential.Configured && current.BaseURL != baseURL && mode != CredentialClear && mode != CredentialReplace {
		return ErrCredentialDestinationChanged
	}
	return nil
}

// WithCredentialAtRevision borrows the credential for an exact active catalog
// revision. It is intended for management probes, which may legitimately test
// a disabled Backend before enabling it.
func (repository *Repository) WithCredentialAtRevision(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	callback func(CredentialType, []byte) error,
) error {
	return repository.withCredentialAtRevision(ctx, backendID, expectedRevision, false, callback)
}

// WithEnabledCredentialAtRevision is the monitor/proxy variant. In addition
// to the revision check it refuses a Backend that is no longer enabled.
func (repository *Repository) WithEnabledCredentialAtRevision(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	callback func(CredentialType, []byte) error,
) error {
	return repository.withCredentialAtRevision(ctx, backendID, expectedRevision, true, callback)
}

// withCredentialAtRevision decrypts into a borrowed byte slice, invokes the
// callback only after the database read is complete, and clears the slice on
// return. Callback errors are replaced by a stable sentinel so a callback
// cannot accidentally reflect a secret into logs or an API response.
func (repository *Repository) withCredentialAtRevision(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	requireEnabled bool,
	callback func(CredentialType, []byte) error,
) error {
	if strings.TrimSpace(backendID) == "" || expectedRevision < 1 || callback == nil {
		return fmt.Errorf("%w: Backend id, revision, and credential callback are required", ErrInvalidInput)
	}

	var actualRevision int64
	var verifiedRevision int64
	var enabled int
	var credentialType sql.NullString
	var keyID sql.NullString
	var envelopeVersion sql.NullInt64
	var algorithm sql.NullString
	var nonce []byte
	var ciphertext []byte
	err := repository.db.QueryRowContext(ctx, `
SELECT
    b.revision, b.enabled, COALESCE(b.verified_revision, 0),
    c.credential_type, c.key_id, c.envelope_version,
    c.algorithm, c.nonce, c.ciphertext
FROM backends AS b
LEFT JOIN backend_credentials AS c ON c.backend_id = b.id
WHERE b.id = ? AND b.archived_at IS NULL`, backendID).Scan(
		&actualRevision, &enabled, &verifiedRevision,
		&credentialType, &keyID, &envelopeVersion, &algorithm, &nonce, &ciphertext,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBackendNotFound
	}
	if err != nil {
		return fmt.Errorf("read Backend credential envelope: %w", err)
	}
	if actualRevision != expectedRevision {
		return ErrStaleProbeResult
	}
	if requireEnabled && (enabled != 1 || verifiedRevision != actualRevision) {
		return ErrBackendNotEnabled
	}
	if !credentialType.Valid {
		if err := callback(CredentialNone, nil); err != nil {
			return ErrCredentialCallback
		}
		return nil
	}
	if !keyID.Valid || !envelopeVersion.Valid || !algorithm.Valid {
		return ErrCredentialEnvelope
	}
	envelope := credentialEnvelope{
		Type:            CredentialType(credentialType.String),
		KeyID:           keyID.String,
		EnvelopeVersion: int(envelopeVersion.Int64),
		Algorithm:       algorithm.String,
		Nonce:           nonce,
		Ciphertext:      ciphertext,
	}
	plaintext, err := repository.cipher.decrypt(backendID, envelope)
	if err != nil {
		clearBytes(plaintext)
		return ErrCredentialEnvelope
	}
	defer clearBytes(plaintext)
	if err := callback(envelope.Type, plaintext); err != nil {
		return ErrCredentialCallback
	}
	return nil
}
