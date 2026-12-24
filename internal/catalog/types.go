// Package catalog persists the Backend catalog and provider discovery state.
// It deliberately performs no DNS, HTTP, or other network I/O.
package catalog

import (
	"errors"
	"time"
)

type Provider string

const (
	ProviderAuto          Provider = "auto"
	ProviderLlamaCPP      Provider = "llama_cpp"
	ProviderVLLM          Provider = "vllm"
	ProviderSGLang        Provider = "sglang"
	ProviderLMStudio      Provider = "lmstudio"
	ProviderOllama        Provider = "ollama"
	ProviderGenericOpenAI Provider = "generic_openai"
)

type ProviderConfidence string

const (
	ConfidenceHigh   ProviderConfidence = "high"
	ConfidenceMedium ProviderConfidence = "medium"
	ConfidenceLow    ProviderConfidence = "low"
)

type ProviderEvidenceSource string

const (
	EvidenceSourceVersion   ProviderEvidenceSource = "version"
	EvidenceSourceProps     ProviderEvidenceSource = "props"
	EvidenceSourceModelInfo ProviderEvidenceSource = "model_info"
	EvidenceSourceModels    ProviderEvidenceSource = "models"
)

type ProviderEvidenceCode string

const (
	EvidenceCodeVLLMVersion     ProviderEvidenceCode = "vllm_version"
	EvidenceCodeLlamaCPPProps   ProviderEvidenceCode = "llama_cpp_props"
	EvidenceCodeSGLangModelInfo ProviderEvidenceCode = "sglang_model_info"
	EvidenceCodeGenericModels   ProviderEvidenceCode = "generic_models"
)

// ProviderEvidence is a bounded, typed fingerprint result. Summary must be a
// redacted description assembled by trusted adapter code, never a raw
// upstream response body.
type ProviderEvidence struct {
	Provider   Provider
	Source     ProviderEvidenceSource
	Code       ProviderEvidenceCode
	Confidence ProviderConfidence
	ObservedAt time.Time
	ExpiresAt  *time.Time
	Summary    string
}

type CredentialType string

const (
	CredentialNone   CredentialType = "none"
	CredentialBearer CredentialType = "bearer"
)

type CredentialView struct {
	Type       CredentialType `json:"type"`
	Configured bool           `json:"configured"`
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
	VerifiedRevision   int64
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

// CredentialUpdate makes update credential semantics explicit.  Preserve is
// distinct from Clear, and secrets remain write-only inputs.
type CredentialUpdateMode string

const (
	CredentialPreserve CredentialUpdateMode = "preserve"
	CredentialReplace  CredentialUpdateMode = "replace"
	CredentialClear    CredentialUpdateMode = "clear"
)

type CredentialUpdate struct {
	Mode   CredentialUpdateMode
	Secret []byte
}

func PreserveCredential() CredentialUpdate {
	return CredentialUpdate{Mode: CredentialPreserve}
}

func ReplaceCredential(secret []byte) CredentialUpdate {
	return CredentialUpdate{Mode: CredentialReplace, Secret: secret}
}

func RemoveCredential() CredentialUpdate {
	return CredentialUpdate{Mode: CredentialClear}
}

// VerifiedProbeSnapshot contains only bounded, fully parsed observations from
// network work that completed before a catalog transaction starts.  It never
// contains an upstream response body or credential.
type VerifiedProbeSnapshot struct {
	ObservedAt         time.Time
	EffectiveProvider  Provider
	ProviderConfidence ProviderConfidence
	HealthState        HealthState
	LatencyMillis      int64
	ReasonCode         HealthReasonCode
	Models             ModelDiscoveryResult
	ProviderEvidence   []ProviderEvidence
}

// CreateVerifiedBackendInput creates an enabled Backend from a successful
// out-of-transaction probe.  Disabled drafts continue to use Create.
type CreateVerifiedBackendInput struct {
	Name               string
	BaseURL            string
	ConfiguredProvider Provider
	Credential         CredentialInput
	Probe              VerifiedProbeSnapshot
}

// UpdateVerifiedBackendInput atomically commits connection-affecting changes,
// an optional credential mutation, and the already-validated probe snapshot.
// It is also the only way to transition a disabled Backend to enabled.
type UpdateVerifiedBackendInput struct {
	Name               string
	BaseURL            string
	ConfiguredProvider Provider
	Credential         CredentialUpdate
	Probe              VerifiedProbeSnapshot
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
	MutationReconcileModels   MutationKind = "reconcile_models"
	MutationCreateVerified    MutationKind = "create_verified"
	MutationUpdateVerified    MutationKind = "update_verified"
	MutationUpdateToDisabled  MutationKind = "update_to_disabled"
	MutationUpdateDraft       MutationKind = MutationUpdateToDisabled
)

// Mutation is safe for audit extensions: it contains field names, never a
// credential secret or a full Backend URL.
type Mutation struct {
	Kind          MutationKind
	BackendID     string
	Revision      int64
	ChangedFields []string
	ReasonCode    HealthReasonCode
}

type HealthState string

const (
	HealthUnknown   HealthState = "unknown"
	HealthHealthy   HealthState = "healthy"
	HealthDegraded  HealthState = "degraded"
	HealthUnhealthy HealthState = "unhealthy"
	HealthDisabled  HealthState = "disabled"
)

type HealthReasonCode string

const (
	ReasonProbeOK              HealthReasonCode = "probe_ok"
	ReasonOverloaded           HealthReasonCode = "overloaded"
	ReasonAuthenticationFailed HealthReasonCode = "authentication_failed"
	ReasonLoading              HealthReasonCode = "loading"
	ReasonUpstreamServerError  HealthReasonCode = "upstream_server_error"
	ReasonUnexpectedStatus     HealthReasonCode = "unexpected_status"
	ReasonInvalidResponse      HealthReasonCode = "invalid_response"
	ReasonTransportFailure     HealthReasonCode = "transport_failure"
	ReasonTimeout              HealthReasonCode = "timeout"

	ReasonConfigurationChanged HealthReasonCode = "catalog_configuration_changed"
	ReasonCredentialChanged    HealthReasonCode = "catalog_credential_changed"
	ReasonBackendDisabled      HealthReasonCode = "catalog_backend_disabled"
	ReasonBackendEnabled       HealthReasonCode = "catalog_backend_enabled"
	ReasonBackendArchived      HealthReasonCode = "catalog_backend_archived"
	ReasonLegacyQuarantined    HealthReasonCode = "catalog_legacy_quarantined"
	ReasonCircuitOpened        HealthReasonCode = "circuit_opened"
	ReasonCircuitHalfOpened    HealthReasonCode = "circuit_half_opened"
	ReasonCircuitRecovered     HealthReasonCode = "circuit_recovered"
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
	ID                  string
	BackendID           string
	UpstreamModelID     string
	OwnedBy             string
	Availability        ModelAvailability
	FirstSeenAt         int64
	LastSeenAt          int64
	DetectedConcurrency int
	UnavailableSince    *int64
	MetadataJSON        string
}

type ModelCursor struct {
	UpstreamModelID string
	ID              string
}

type ModelPage struct {
	Items      []PhysicalModel
	NextCursor *ModelCursor
}

type ModelSummary struct {
	Available   int
	Unavailable int
}

// LogicalModel is the stable model identifier exposed to inference clients.
// Targets contain only safe catalog projections and never Backend URLs or
// credentials.
type LogicalModel struct {
	Rules       []RouteRule
	ID          string
	Name        string
	Description string
	Enabled     bool
	Revision    int64
	Targets     []RouteTarget
	CreatedAt   int64
	UpdatedAt   int64
	ArchivedAt  *int64
}

// RoutableLogicalModel is the minimal inference-safe projection. It omits the
// internal target and Backend topology that must not cross the inference API.
type RoutableLogicalModel struct {
	FullReasoningEffort bool // all eligible targets implement the six numeric levels and off
	ID                  string
	Name                string
	CreatedAt           int64
	SupportsVideo       bool
	SupportsVision      bool  // all currently eligible targets accept image input
	ContextLength       int64 // minimum runtime window across usable targets; zero means unknown
}

// DispatchModel is an inference-internal snapshot. Unlike management or
// protocol resources it includes the routing topology needed to contact an
// upstream, but never includes a Backend credential.
type DispatchModel struct {
	Rules    []RouteRule
	ID       string
	Name     string
	Revision int64
	Targets  []DispatchTarget
}

type DispatchTarget struct {
	Provider        Provider
	PolicyJSON      string
	MetadataJSON    string
	PhysicalModelID string
	BackendID       string
	BackendRevision int64
	BaseURL         string
	UpstreamModelID string
	Weight          int
	AutoConcurrency bool
	MaxConcurrency  int
}

type RouteTarget struct {
	Policy          TargetPolicy
	PhysicalModelID string
	BackendID       string
	BackendName     string
	UpstreamModelID string
	Availability    ModelAvailability
	Enabled         bool
	Weight          int
	AutoConcurrency bool
	MaxConcurrency  int
	CreatedAt       int64
	UpdatedAt       int64
}

type RouteTargetInput struct {
	Policy          TargetPolicy
	PhysicalModelID string
	Enabled         bool
	Weight          int
	AutoConcurrency bool
	MaxConcurrency  int
}

type CreateLogicalModelInput struct {
	Rules       []RouteRule
	Name        string
	Description string
	Enabled     bool
	Targets     []RouteTargetInput
}

// UpdateLogicalModelInput is a complete replacement of mutable fields. API
// adapters may implement field-level PATCH by first reading the current value.
type UpdateLogicalModelInput struct {
	Rules       []RouteRule
	Name        string
	Description string
	Enabled     bool
	Targets     []RouteTargetInput
}

type HealthEvent struct {
	ID                   int64
	BackendID            string
	PreviousHealthState  HealthState
	HealthState          HealthState
	PreviousCircuitState CircuitState
	CircuitState         CircuitState
	ReasonCode           HealthReasonCode
	ObservedAt           int64
	BackendRevision      int64
}

type HealthEventPage struct {
	Items        []HealthEvent
	NextBeforeID *int64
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
	ErrCredentialCallback      = errors.New("credential callback failed")
	ErrVerifiedProbeRequired   = errors.New("verified probe snapshot required")
	ErrBackendNotEnabled       = errors.New("backend is not enabled")
	ErrProbeNotPermitted       = errors.New("backend health probe is not permitted")
	ErrProbeLeaseExpired       = errors.New("backend health probe lease expired")
	ErrLogicalModelNotFound    = errors.New("logical model not found")
	ErrLogicalModelConflict    = errors.New("logical model conflict")
	ErrVideoUnavailable        = errors.New("no video-capable target")
	ErrVideoLimit              = errors.New("video count exceeds target limit")
	ErrVisionUnavailable       = errors.New("no vision-capable target")
	ErrLogicalModelUnavailable = errors.New("logical model unavailable")
)
