package catalog

import (
	"context"
	"fmt"
	"strings"
)

// AuditMetadata is bounded request context for an authenticated management
// mutation. Secrets, request bodies, URLs, and credentials do not belong here.
type AuditMetadata struct {
	ActorAdminID string
	RequestID    string
	RemoteAddr   string
}

type auditMetadataContextKey struct{}

// WithAuditMetadata returns a context carrying immutable, validated audit
// attribution. Background catalog work may omit it and is recorded as system
// activity with a NULL actor.
func WithAuditMetadata(ctx context.Context, metadata AuditMetadata) (context.Context, error) {
	if ctx == nil {
		return nil, fmt.Errorf("%w: audit context must not be nil", ErrInvalidInput)
	}
	if !validAuditText(metadata.ActorAdminID, 128, false) ||
		!validAuditText(metadata.RequestID, 128, true) ||
		!validAuditText(metadata.RemoteAddr, 256, true) {
		return nil, fmt.Errorf("%w: audit metadata is invalid", ErrInvalidInput)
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
