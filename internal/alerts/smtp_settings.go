package alerts

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"slices"
	"strings"
	"unicode/utf8"
)

var ErrPasswordDestinationChanged = errors.New("SMTP account or destination changed without replacing or clearing the password")

type smtpConfiguration struct {
	VersionID string
	Settings  SMTPSettings
	Envelope  *secretEnvelope
	Password  []byte
}

func (repository *Repository) GetSMTPSettings(ctx context.Context) (SMTPSettings, error) {
	if repository == nil || repository.db == nil {
		return SMTPSettings{}, ErrInvalidInput
	}
	configuration, err := readCurrentSMTPConfiguration(ctx, repository.db)
	if errors.Is(err, sql.ErrNoRows) {
		return SMTPSettings{}, nil
	}
	if err != nil {
		return SMTPSettings{}, fmt.Errorf("read SMTP settings: %w", err)
	}
	return configuration.Settings, nil
}

func (repository *Repository) UpdateSMTPSettings(ctx context.Context, input UpdateSMTPInput) (SMTPSettings, error) {
	if repository == nil || repository.db == nil || repository.cipher == nil || !validSMTPInput(input) {
		return SMTPSettings{}, ErrInvalidInput
	}
	defer clear(input.Password)
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return SMTPSettings{}, err
	}
	now := repository.now().UTC().UnixMilli()
	if now < 0 {
		return SMTPSettings{}, ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return SMTPSettings{}, fmt.Errorf("begin SMTP settings update: %w", err)
	}
	defer tx.Rollback()
	current, err := readCurrentSMTPConfiguration(ctx, tx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SMTPSettings{}, fmt.Errorf("read current SMTP settings: %w", err)
	}
	currentRevision := int64(0)
	if err == nil {
		currentRevision = current.Settings.Revision
	}
	if currentRevision != input.ExpectedRevision {
		return SMTPSettings{}, ErrRevisionConflict
	}
	if input.PasswordAction == PasswordRetain && currentRevision > 0 && smtpSettingsEqual(current.Settings, input) {
		return SMTPSettings{}, ErrNoChanges
	}

	nextRevision := currentRevision + 1
	versionID := "smtp-version-" + fmt.Sprintf("%d", nextRevision)
	var envelope *secretEnvelope
	switch input.PasswordAction {
	case PasswordRetain:
		if current.Envelope != nil {
			if !sameSMTPAccount(current.Settings, input) {
				return SMTPSettings{}, ErrPasswordDestinationChanged
			}
			plaintext, openErr := repository.cipher.open(current.VersionID, *current.Envelope)
			if openErr != nil {
				return SMTPSettings{}, openErr
			}
			sealed, sealErr := repository.cipher.seal(versionID, plaintext, repository.random)
			clear(plaintext)
			if sealErr != nil {
				return SMTPSettings{}, sealErr
			}
			envelope = &sealed
		}
	case PasswordSet:
		sealed, sealErr := repository.cipher.seal(versionID, input.Password, repository.random)
		if sealErr != nil {
			return SMTPSettings{}, sealErr
		}
		envelope = &sealed
	case PasswordClear:
		envelope = nil
	}
	if input.Username == "" && envelope != nil || input.Username != "" && envelope == nil {
		return SMTPSettings{}, ErrInvalidInput
	}
	recipientsJSON, err := json.Marshal(input.Recipients)
	if err != nil {
		return SMTPSettings{}, fmt.Errorf("encode SMTP recipients: %w", err)
	}
	var keyID, algorithm any
	var envelopeVersion any
	var nonce, ciphertext any
	if envelope != nil {
		keyID, envelopeVersion, algorithm = envelope.KeyID, envelope.EnvelopeVersion, envelope.Algorithm
		nonce, ciphertext = envelope.Nonce, envelope.Ciphertext
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO notification_channel_versions(
    id, channel_id, version, host, port, tls_mode, username,
    from_address, recipients_json, password_key_id, password_envelope_version,
    password_algorithm, password_nonce, password_ciphertext, created_at
) VALUES (?, 'smtp', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		versionID, nextRevision, input.Host, input.Port, input.TLSMode, input.Username,
		input.FromAddress, string(recipientsJSON), keyID, envelopeVersion, algorithm, nonce, ciphertext, now,
	); err != nil {
		return SMTPSettings{}, fmt.Errorf("insert SMTP settings version: %w", err)
	}
	enabled := 0
	if input.Enabled {
		enabled = 1
	}
	result, err := tx.ExecContext(ctx, `
UPDATE notification_channels
SET enabled = ?, revision = ?, current_version_id = ?, updated_at = ?,
    created_at = CASE WHEN revision = 0 THEN ? ELSE created_at END
WHERE id = 'smtp' AND revision = ?`, enabled, nextRevision, versionID, now, now, currentRevision)
	if err != nil {
		return SMTPSettings{}, fmt.Errorf("advance SMTP settings version: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return SMTPSettings{}, ErrRevisionConflict
	}
	if err := appendSMTPAudit(ctx, tx, metadata, "notification.smtp.update", versionID, now, map[string]any{
		"revision": nextRevision, "enabled": input.Enabled, "tls_mode": input.TLSMode,
		"recipient_count": len(input.Recipients), "password_changed": input.PasswordAction != PasswordRetain,
	}); err != nil {
		return SMTPSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return SMTPSettings{}, fmt.Errorf("commit SMTP settings: %w", err)
	}
	return repository.GetSMTPSettings(ctx)
}

func (repository *Repository) EnqueueTestNotification(ctx context.Context) (Delivery, error) {
	if repository == nil || repository.db == nil {
		return Delivery{}, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Delivery{}, err
	}
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Delivery{}, fmt.Errorf("begin SMTP test enqueue: %w", err)
	}
	defer tx.Rollback()
	configuration, err := readCurrentSMTPConfiguration(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		return Delivery{}, ErrNotFound
	}
	if err != nil {
		return Delivery{}, fmt.Errorf("read SMTP settings for test: %w", err)
	}
	id, err := repository.newNotificationID()
	if err != nil {
		return Delivery{}, err
	}
	if err := insertOutbox(ctx, tx, id, nil, "test", configuration.VersionID,
		"TokenManager SMTP test", "TokenManager SMTP configuration test. No inference content is included.", now); err != nil {
		return Delivery{}, err
	}
	if err := appendSMTPAudit(ctx, tx, metadata, "notification.smtp.test", id, now, map[string]any{"smtp_revision": configuration.Settings.Revision}); err != nil {
		return Delivery{}, err
	}
	if err := tx.Commit(); err != nil {
		return Delivery{}, fmt.Errorf("commit SMTP test enqueue: %w", err)
	}
	return repository.getDelivery(ctx, id)
}

func readCurrentSMTPConfiguration(ctx context.Context, query queryRower) (smtpConfiguration, error) {
	return scanSMTPConfiguration(query.QueryRowContext(ctx, `
SELECT ncv.id, nc.enabled, nc.revision, ncv.host, ncv.port, ncv.tls_mode,
       ncv.username, ncv.from_address, ncv.recipients_json,
       ncv.password_key_id, ncv.password_envelope_version, ncv.password_algorithm,
       ncv.password_nonce, ncv.password_ciphertext, nc.created_at, nc.updated_at
FROM notification_channels nc
JOIN notification_channel_versions ncv ON ncv.id = nc.current_version_id
WHERE nc.id = 'smtp'`))
}

func scanSMTPConfiguration(row scanner) (smtpConfiguration, error) {
	var result smtpConfiguration
	var enabled int
	var recipientsJSON string
	var keyID, algorithm sql.NullString
	var envelopeVersion sql.NullInt64
	var nonce, ciphertext []byte
	if err := row.Scan(
		&result.VersionID, &enabled, &result.Settings.Revision, &result.Settings.Host,
		&result.Settings.Port, &result.Settings.TLSMode, &result.Settings.Username,
		&result.Settings.FromAddress, &recipientsJSON, &keyID, &envelopeVersion,
		&algorithm, &nonce, &ciphertext, &result.Settings.CreatedAt, &result.Settings.UpdatedAt,
	); err != nil {
		return smtpConfiguration{}, err
	}
	if err := json.Unmarshal([]byte(recipientsJSON), &result.Settings.Recipients); err != nil {
		return smtpConfiguration{}, ErrInvalidInput
	}
	result.Settings.Configured = true
	result.Settings.Enabled = enabled == 1
	result.Settings.PasswordConfigured = keyID.Valid
	if keyID.Valid {
		result.Envelope = &secretEnvelope{
			KeyID: keyID.String, EnvelopeVersion: int(envelopeVersion.Int64), Algorithm: algorithm.String,
			Nonce: append([]byte(nil), nonce...), Ciphertext: append([]byte(nil), ciphertext...),
		}
	}
	return result, nil
}

func validSMTPInput(input UpdateSMTPInput) bool {
	if input.ExpectedRevision < 0 || input.PasswordAction != PasswordRetain && input.PasswordAction != PasswordSet && input.PasswordAction != PasswordClear ||
		!validSMTPHost(input.Host) || input.Port < 1 || input.Port > 65535 ||
		input.TLSMode != TLSStartTLS && input.TLSMode != TLSImplicit ||
		!validSMTPUsername(input.Username) || !validEmailAddress(input.FromAddress) ||
		len(input.Recipients) < 1 || len(input.Recipients) > 20 {
		return false
	}
	if input.PasswordAction == PasswordSet && (len(input.Password) < 1 || len(input.Password) > 4096) ||
		input.PasswordAction != PasswordSet && len(input.Password) != 0 {
		return false
	}
	seen := make(map[string]struct{}, len(input.Recipients))
	for _, recipient := range input.Recipients {
		if !validEmailAddress(recipient) {
			return false
		}
		canonical := strings.ToLower(recipient)
		if _, exists := seen[canonical]; exists {
			return false
		}
		seen[canonical] = struct{}{}
	}
	return true
}

func validSMTPHost(value string) bool {
	if value == "" || value != strings.TrimSpace(value) || len(value) > 253 || !utf8.ValidString(value) {
		return false
	}
	if net.ParseIP(value) != nil {
		return true
	}
	labels := strings.Split(value, ".")
	for _, label := range labels {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for index := range len(label) {
			character := label[index]
			if character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func validSMTPUsername(value string) bool {
	return len(value) <= 320 && utf8.ValidString(value) && !strings.ContainsAny(value, "\r\n\x00")
}

func validEmailAddress(value string) bool {
	if len(value) < 3 || len(value) > 320 || !utf8.ValidString(value) || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	for index := range len(value) {
		if value[index] < 0x21 || value[index] > 0x7e {
			return false
		}
	}
	parsed, err := mail.ParseAddress(value)
	return err == nil && parsed.Name == "" && parsed.Address == value
}

func sameSMTPAccount(current SMTPSettings, input UpdateSMTPInput) bool {
	sameHost := strings.EqualFold(current.Host, input.Host)
	if !sameHost {
		if ip := net.ParseIP(current.Host); ip != nil {
			sameHost = ip.Equal(net.ParseIP(input.Host))
		}
	}
	return sameHost && current.Port == input.Port && current.Username == input.Username && current.TLSMode == input.TLSMode
}

func smtpSettingsEqual(current SMTPSettings, input UpdateSMTPInput) bool {
	return current.Enabled == input.Enabled && current.Host == input.Host && current.Port == input.Port &&
		current.TLSMode == input.TLSMode && current.Username == input.Username &&
		current.FromAddress == input.FromAddress && slices.Equal(current.Recipients, input.Recipients)
}

func (repository *Repository) newNotificationID() (string, error) {
	material := make([]byte, 16)
	if _, err := io.ReadFull(repository.random, material); err != nil {
		return "", fmt.Errorf("generate notification id: %w", err)
	}
	return "notification-" + base64.RawURLEncoding.EncodeToString(material), nil
}

func appendSMTPAudit(ctx context.Context, tx *sql.Tx, metadata AuditMetadata, eventType, resourceID string, now int64, details map[string]any) error {
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_logs(
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, ?, 'success', 'notification', ?, ?, ?, ?, ?)`,
		metadata.ActorAdminID, eventType, resourceID, metadata.RequestID, metadata.RemoteAddr, string(encoded), now); err != nil {
		return fmt.Errorf("append SMTP audit: %w", err)
	}
	return nil
}
