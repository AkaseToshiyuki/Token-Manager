package billing

import (
	"context"
	"errors"
)

type Status string

const (
	StatusActive   Status = "active"
	StatusArchived Status = "archived"
)

type ModelRate struct {
	LogicalModelID string `json:"logical_model_id"`
	InputRate      int64  `json:"input_rate"`
	OutputRate     int64  `json:"output_rate"`
}

type Version struct {
	ID                string      `json:"id"`
	PlanID            string      `json:"plan_id"`
	Version           int64       `json:"version"`
	AllowEstimated    bool        `json:"allow_estimated"`
	DefaultInputRate  int64       `json:"default_input_rate"`
	DefaultOutputRate int64       `json:"default_output_rate"`
	ModelRates        []ModelRate `json:"model_rates"`
	CreatedAt         int64       `json:"created_at"`
}

type Plan struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Currency   string    `json:"currency"`
	Status     Status    `json:"status"`
	Revision   int64     `json:"revision"`
	Versions   []Version `json:"versions"`
	CreatedAt  int64     `json:"created_at"`
	UpdatedAt  int64     `json:"updated_at"`
	ArchivedAt *int64    `json:"archived_at"`
}

type VersionInput struct {
	AllowEstimated    bool
	DefaultInputRate  int64
	DefaultOutputRate int64
	ModelRates        []ModelRate
}

type CreatePlanInput struct {
	Name     string
	Currency string
	Version  VersionInput
}

type Assignment struct {
	ID               string `json:"id"`
	APIKeyID         string `json:"api_key_id"`
	APIKeyName       string `json:"api_key_name"`
	APIKeyPrefix     string `json:"api_key_prefix"`
	PricingVersionID string `json:"pricing_version_id"`
	PlanID           string `json:"plan_id"`
	PlanName         string `json:"plan_name"`
	PlanVersion      int64  `json:"plan_version"`
	Currency         string `json:"currency"`
	ValidFrom        int64  `json:"valid_from"`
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
	ErrInvalidInput     = errors.New("invalid billing input")
	ErrNotFound         = errors.New("billing resource not found")
	ErrConflict         = errors.New("billing resource conflict")
	ErrRevisionConflict = errors.New("billing revision conflict")
	ErrNoChanges        = errors.New("billing mutation has no changes")
	ErrForbidden        = errors.New("billing mutation requires owner attribution")
)
