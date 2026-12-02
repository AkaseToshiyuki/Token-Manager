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

type TLSMode string

const (
	TLSStartTLS TLSMode = "starttls"
	TLSImplicit TLSMode = "tls"
)

type SMTPSettings struct {
	Configured         bool     `json:"configured"`
	Enabled            bool     `json:"enabled"`
	Revision           int64    `json:"revision"`
	Host               string   `json:"host"`
	Port               int      `json:"port"`
	TLSMode            TLSMode  `json:"tls_mode"`
	Username           string   `json:"username"`
	PasswordConfigured bool     `json:"password_configured"`
	FromAddress        string   `json:"from_address"`
	Recipients         []string `json:"recipients"`
	CreatedAt          int64    `json:"created_at"`
	UpdatedAt          int64    `json:"updated_at"`
}

type PasswordAction string

const (
	PasswordRetain PasswordAction = "retain"
	PasswordSet    PasswordAction = "set"
	PasswordClear  PasswordAction = "clear"
)

type UpdateSMTPInput struct {
	ExpectedRevision int64
	Enabled          bool
	Host             string
	Port             int
	TLSMode          TLSMode
	Username         string
	PasswordAction   PasswordAction
	Password         []byte
	FromAddress      string
	Recipients       []string
}

type DeliveryStatus string

const (
	DeliveryPending DeliveryStatus = "pending"
	DeliverySending DeliveryStatus = "sending"
	DeliverySent    DeliveryStatus = "sent"
	DeliveryFailed  DeliveryStatus = "failed"
)

type Delivery struct {
	ID            string         `json:"id"`
	IncidentID    *string        `json:"incident_id"`
	EventType     string         `json:"event_type"`
	Status        DeliveryStatus `json:"status"`
	AttemptCount  int64          `json:"attempt_count"`
	NextAttemptAt int64          `json:"next_attempt_at"`
	LastErrorCode *string        `json:"last_error_code"`
	CreatedAt     int64          `json:"created_at"`
	SentAt        *int64         `json:"sent_at"`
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
	ErrInvalidInput      = errors.New("invalid alert input")
	ErrNotFound          = errors.New("alert incident not found")
	ErrRevisionConflict  = errors.New("alert incident revision conflict")
	ErrNoChanges         = errors.New("alert incident has no changes")
	ErrForbidden         = errors.New("alert mutation requires owner attribution")
	ErrSecretUnavailable = errors.New("alert secret cipher is unavailable")
)
