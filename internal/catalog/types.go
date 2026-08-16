// Package catalog persists the Backend catalog and provider discovery state.
// It deliberately performs no DNS, HTTP, or other network I/O.
package catalog

import "errors"

type Provider string

const (
	ProviderAuto          Provider = "auto"
	ProviderLlamaCPP      Provider = "llama_cpp"
	ProviderVLLM          Provider = "vllm"
	ProviderGenericOpenAI Provider = "generic_openai"
)

type ProviderConfidence string

const (
	ConfidenceHigh   ProviderConfidence = "high"
	ConfidenceMedium ProviderConfidence = "medium"
	ConfidenceLow    ProviderConfidence = "low"
)

type CredentialType string

const (
	CredentialNone   CredentialType = "none"
	CredentialBearer CredentialType = "bearer"
)

type CredentialView struct {
	Type       CredentialType
	Configured bool
}

// CredentialInput is write-only input. Backend values returned by the
// repository contain only CredentialView and never include Secret.
type CredentialInput struct {
	Type   CredentialType
	Secret []byte
}

func NoCredential() CredentialInput {
	return CredentialInput{Type: CredentialNone}
}

func BearerCredential(secret []byte) CredentialInput {
	return CredentialInput{Type: CredentialBearer, Secret: secret}
}

type Backend struct {
	ID                 string
	Name               string
	BaseURL            string
	ConfiguredProvider Provider
	EffectiveProvider  Provider
	ProviderConfidence ProviderConfidence
	Credential         CredentialView
	Enabled            bool
	Revision           int64
	CreatedAt          int64
	UpdatedAt          int64
	ArchivedAt         *int64
}

type CreateBackendInput struct {
	Name               string
	BaseURL            string
	ConfiguredProvider Provider
	EffectiveProvider  Provider
	ProviderConfidence ProviderConfidence
	Enabled            bool
	Credential         CredentialInput
}

// UpdateBackendInput is a complete replacement of mutable catalog fields.
// Update preserves the credential; callers must use ReplaceBearerCredential
// or ClearCredential for the other two PATCH credential semantics.
type UpdateBackendInput struct {
	Name               string
	BaseURL            string
	ConfiguredProvider Provider
	EffectiveProvider  Provider
	ProviderConfidence ProviderConfidence
}

type MutationKind string

const (
	MutationCreate            MutationKind = "create"
	MutationUpdate            MutationKind = "update"
	MutationEnable            MutationKind = "enable"
	MutationDisable           MutationKind = "disable"
	MutationReplaceCredential MutationKind = "replace_credential"
	MutationClearCredential   MutationKind = "clear_credential"
	MutationArchive           MutationKind = "archive"
)

// Mutation is safe for audit extensions: it contains field names, never a
// credential secret or a full Backend URL.
type Mutation struct {
	Kind          MutationKind
	BackendID     string
	Revision      int64
	ChangedFields []string
}

type HealthState string

const (
	HealthUnknown   HealthState = "unknown"
	HealthHealthy   HealthState = "healthy"
	HealthDegraded  HealthState = "degraded"
	HealthUnhealthy HealthState = "unhealthy"
	HealthDisabled  HealthState = "disabled"
)

type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

type ModelAvailability string

const (
	ModelAvailable   ModelAvailability = "available"
	ModelUnavailable ModelAvailability = "unavailable"
)

type DiscoveredModel struct {
	UpstreamModelID string
	OwnedBy         string
	MetadataJSON    string
}

// ModelDiscoveryResult must be marked Complete only after the caller has
// successfully parsed and validated the entire upstream response.
type ModelDiscoveryResult struct {
	Complete bool
	Models   []DiscoveredModel
}

type PhysicalModel struct {
	ID               string
	BackendID        string
	UpstreamModelID  string
	OwnedBy          string
	Availability     ModelAvailability
	FirstSeenAt      int64
	LastSeenAt       int64
	UnavailableSince *int64
	MetadataJSON     string
}

var (
	ErrInvalidInput            = errors.New("invalid catalog input")
	ErrBackendNotFound         = errors.New("backend not found")
	ErrBackendConflict         = errors.New("backend conflict")
	ErrRevisionConflict        = errors.New("backend revision conflict")
	ErrNoChanges               = errors.New("catalog update has no changes")
	ErrStaleProbeResult        = errors.New("stale probe result")
	ErrIncompleteModelSnapshot = errors.New("model snapshot is incomplete")
	ErrCredentialEnvelope      = errors.New("invalid credential envelope")
)
