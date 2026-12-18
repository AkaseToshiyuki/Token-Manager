package apikey

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

type auditMetadataContextKey struct{}

func WithAuditMetadata(ctx context.Context, metadata AuditMetadata) (context.Context, error) {
	if ctx == nil || !validAuditText(metadata.ActorAdminID, 128, false) ||
		!validAuditText(metadata.RequestID, 128, true) ||
		!validAuditText(metadata.RemoteAddr, 256, true) {
		return nil, fmt.Errorf("%w: invalid API Key audit metadata", ErrInvalidInput)
	}
	return context.WithValue(ctx, auditMetadataContextKey{}, metadata), nil
}

func auditMetadataFromContext(ctx context.Context) AuditMetadata {
	if ctx == nil {
		return AuditMetadata{}
	}
	metadata, _ := ctx.Value(auditMetadataContextKey{}).(AuditMetadata)
	return metadata
}

func validAuditText(value string, maximum int, allowEmpty bool) bool {
	if (!allowEmpty && value == "") || len(value) > maximum || value != strings.TrimSpace(value) {
		return false
	}
	for _, character := range []byte(value) {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	return true
}

func appendAudit(
	ctx context.Context,
	tx *sql.Tx,
	apiKeyID string,
	credentialID string,
	kind string,
	revision int64,
	changedFields []string,
	now int64,
) error {
	if apiKeyID == "" || revision < 1 || !validAuditKind(kind) {
		return fmt.Errorf("%w: invalid API Key audit event", ErrInvalidInput)
	}
	for _, field := range changedFields {
		if !validAuditField(field) {
			return fmt.Errorf("%w: invalid API Key audit field", ErrInvalidInput)
		}
	}
	details, err := json.Marshal(struct {
		Kind          string   `json:"kind"`
		Revision      int64    `json:"revision"`
		CredentialID  string   `json:"credential_id,omitempty"`
		ChangedFields []string `json:"changed_fields,omitempty"`
	}{
		Kind: kind, Revision: revision, CredentialID: credentialID,
		ChangedFields: append([]string(nil), changedFields...),
	})
	if err != nil {
		return fmt.Errorf("encode API Key audit: %w", err)
	}
	metadata := auditMetadataFromContext(ctx)
	var actor any
	if metadata.ActorAdminID != "" {
		actor = metadata.ActorAdminID
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_logs (
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, ?, 'success', 'api_key', ?, ?, ?, ?, ?)`,
		actor, "api_key."+kind, apiKeyID, metadata.RequestID,
		metadata.RemoteAddr, string(details), now); err != nil {
		return fmt.Errorf("append API Key audit: %w", err)
	}
	return nil
}

func validAuditKind(kind string) bool {
	switch kind {
	case "create", "update", "rotate", "reveal", "revoke", "pause", "resume", "purge":
		return true
	default:
		return false
	}
}

func validAuditField(field string) bool {
	switch field {
	case "prefix", "name", "priority", "scopes", "model_grants", "expires_at", "limits", "credential", "status", "paused":
		return true
	default:
		return false
	}
}
