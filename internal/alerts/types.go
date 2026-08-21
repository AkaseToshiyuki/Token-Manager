package alerts

import (
	"context"
	"errors"
)

type IncidentStatus string

const (
	StatusOpen         IncidentStatus = "open"
	StatusAcknowledged IncidentStatus = "acknowledged"
	StatusResolved     IncidentStatus = "resolved"
)

type Incident struct {
	ID                    string         `json:"id"`
	Kind                  string         `json:"kind"`
	Severity              string         `json:"severity"`
	ResourceType          string         `json:"resource_type"`
	ResourceID            string         `json:"resource_id"`
	ResourceName          string         `json:"resource_name"`
	Status                IncidentStatus `json:"status"`
	ReasonCode            string         `json:"reason_code"`
	Revision              int64          `json:"revision"`
	OpenedAt              int64          `json:"opened_at"`
	LastObservedAt        int64          `json:"last_observed_at"`
	AcknowledgedAt        *int64         `json:"acknowledged_at"`
	AcknowledgedByAdminID *string        `json:"acknowledged_by_admin_id"`
	ResolvedAt            *int64         `json:"resolved_at"`
}

type AuditMetadata struct {
	ActorAdminID string
	RequestID    string
	RemoteAddr   string
}

type auditContextKey struct{}

func WithAuditMetadata(ctx context.Context, metadata AuditMetadata) context.Context {
	return context.WithValue(ctx, auditContextKey{}, metadata)
}

var (
	ErrInvalidInput     = errors.New("invalid alert input")
	ErrNotFound         = errors.New("alert incident not found")
	ErrRevisionConflict = errors.New("alert incident revision conflict")
	ErrNoChanges        = errors.New("alert incident has no changes")
	ErrForbidden        = errors.New("alert mutation requires owner attribution")
)
