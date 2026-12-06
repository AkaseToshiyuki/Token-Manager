// Package provider implements bounded, origin-agnostic provider probes.
//
// Adapters in this package never receive a base URL, an http.Client, or
// arbitrary request headers. They can only ask a caller-provided ProbeClient
// for one of the constant relative paths defined by the adapter itself.
package provider

import (
	"context"
	"errors"
)

const (
	MaxFingerprintBodyBytes int64 = 64 << 10
	MaxModelsBodyBytes      int64 = 2 << 20
	MaxDiscoveredModels           = 10_000
)

type Kind string

const (
	KindAuto          Kind = "auto"
	KindVLLM          Kind = "vllm"
	KindSGLang        Kind = "sglang"
	KindLlamaCPP      Kind = "llama_cpp"
	KindLMStudio      Kind = "lmstudio"
	KindOllama        Kind = "ollama"
	KindGenericOpenAI Kind = "generic_openai"
)

type Confidence string

const (
	ConfidenceHigh   Confidence = "high"
	ConfidenceMedium Confidence = "medium"
	ConfidenceLow    Confidence = "low"
)

// HTTPResponse contains only the bounded response fields provider adapters
// need. The concrete ProbeClient is responsible for fixed-origin auth, SSRF
// policy, redirects, TLS, timeouts, and enforcing the requested body limit.
type HTTPResponse struct {
	StatusCode int
	Body       []byte
}

type ProbeClient interface {
	Get(ctx context.Context, path string, maxBodyBytes int64) (HTTPResponse, error)
}

type Adapter interface {
	Kind() Kind
	Fingerprint(context.Context, ProbeClient) (Detection, error)
	CheckHealth(context.Context, ProbeClient) (HealthObservation, error)
	DiscoverModels(context.Context, ProbeClient) (Discovery, error)
}

type EvidenceSource string

const (
	EvidenceVersionEndpoint   EvidenceSource = "version_endpoint"
	EvidencePropsEndpoint     EvidenceSource = "props_endpoint"
	EvidenceModelInfoEndpoint EvidenceSource = "model_info_endpoint"
	EvidenceModelsEndpoint    EvidenceSource = "models_endpoint"
)

type EvidenceCode string

const (
	EvidenceVLLMVersionJSON     EvidenceCode = "vllm_version_json"
	EvidenceLlamaPropsJSON      EvidenceCode = "llama_props_json"
	EvidenceSGLangModelInfoJSON EvidenceCode = "sglang_model_info_json"
	EvidenceOpenAIModels        EvidenceCode = "openai_models_json"
)

// Detection contains fixed evidence only. Summary never incorporates an
// upstream field, response body, URL, or credential.
type Detection struct {
	Matched    bool
	Provider   Kind
	Confidence Confidence
	Source     EvidenceSource
	Code       EvidenceCode
	Summary    string
}

type HealthSignal string

const (
	HealthSuccess      HealthSignal = "success"
	HealthSoftOverload HealthSignal = "soft_overload"
	HealthHardFailure  HealthSignal = "hard_failure"
)

type HealthReason string

const (
	ReasonProbeOK              HealthReason = "probe_ok"
	ReasonOverloaded           HealthReason = "overloaded"
	ReasonAuthenticationFailed HealthReason = "authentication_failed"
	ReasonLoading              HealthReason = "loading"
	ReasonUpstreamServerError  HealthReason = "upstream_server_error"
	ReasonUnexpectedStatus     HealthReason = "unexpected_status"
	ReasonInvalidResponse      HealthReason = "invalid_response"
	ReasonTransportFailure     HealthReason = "transport_failure"
	ReasonTimeout              HealthReason = "timeout"
)

type HealthObservation struct {
	Signal HealthSignal
	Reason HealthReason
}

// Model is the complete allowlisted projection of one upstream model item.
// Unknown upstream fields are intentionally absent.
type Model struct {
	ID                  string
	OwnedBy             string
	ContextWindowTokens *int64
	// RuntimeContextWindow is per sequence, verified by the selected adapter.
	// Zero is unknown; ContextWindowTokens may instead be a training maximum.
	RuntimeContextWindow int64
	VideoInput           *bool
	VisionInput          *bool // nil when the model listing omits its input modalities.
	ReasoningLevels      []string
	ReportedConcurrency  int
}

type Discovery struct {
	Complete bool
	Models   []Model
}

// Selection keeps administrator intent separate from automatic evidence.
// For a non-auto Configured value Effective is always exactly Configured.
type Selection struct {
	Configured Kind
	Effective  Kind
	Evidence   Detection
	Mismatch   bool
}

type ErrorCode string

const (
	CodeInvalidProvider       ErrorCode = "invalid_provider"
	CodeDetectionInconclusive ErrorCode = "provider_detection_inconclusive"
	CodeProbeFailed           ErrorCode = "probe_failed"
	CodeProbeTimeout          ErrorCode = "probe_timeout"
	CodeProbeCanceled         ErrorCode = "probe_canceled"
	CodeProbeTLSFailed        ErrorCode = "probe_tls_failed"
	CodeDestinationDenied     ErrorCode = "destination_not_allowed"
	CodeRedirectForbidden     ErrorCode = "redirect_forbidden"
	CodeResponseTooLarge      ErrorCode = "response_too_large"
	CodeInvalidResponse       ErrorCode = "invalid_response"
	CodeAuthenticationFailed  ErrorCode = "authentication_failed"
	CodeOverloaded            ErrorCode = "overloaded"
	CodeUnexpectedStatus      ErrorCode = "unexpected_status"
)

// Error deliberately has no cause or dynamic message, so even a malicious
// upstream error cannot escape through logs that print this value.
type Error struct {
	Code ErrorCode
}

func (err *Error) Error() string {
	switch err.Code {
	case CodeInvalidProvider:
		return "provider is invalid"
	case CodeDetectionInconclusive:
		return "provider detection is inconclusive"
	case CodeProbeCanceled:
		return "provider probe was canceled"
	case CodeProbeTimeout:
		return "provider probe timed out"
	case CodeProbeTLSFailed:
		return "provider TLS verification failed"
	case CodeDestinationDenied:
		return "provider destination is not allowed"
	case CodeRedirectForbidden:
		return "provider redirect is forbidden"
	case CodeResponseTooLarge:
		return "provider response is too large"
	case CodeInvalidResponse:
		return "provider response is invalid"
	case CodeAuthenticationFailed:
		return "provider authentication failed"
	case CodeOverloaded:
		return "provider is overloaded"
	case CodeUnexpectedStatus:
		return "provider returned an unexpected status"
	default:
		return "provider probe failed"
	}
}

func (err *Error) Is(target error) bool {
	other, ok := target.(*Error)
	return ok && err.Code == other.Code
}

func newError(code ErrorCode) error { return &Error{Code: code} }

// NewProbeFailure lets the fixed-origin HTTP bridge preserve a safe failure
// class without passing through a cause, URL, IP address, or credential. Any
// non-probe code is deliberately collapsed to CodeProbeFailed.
func NewProbeFailure(code ErrorCode) error {
	switch code {
	case CodeProbeFailed, CodeProbeTimeout, CodeProbeCanceled,
		CodeProbeTLSFailed, CodeDestinationDenied, CodeRedirectForbidden,
		CodeResponseTooLarge:
		return newError(code)
	default:
		return newError(CodeProbeFailed)
	}
}

func CodeOf(err error) (ErrorCode, bool) {
	var classified *Error
	if !errors.As(err, &classified) {
		return "", false
	}
	return classified.Code, true
}
