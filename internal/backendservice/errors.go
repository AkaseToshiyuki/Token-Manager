package backendservice

import (
	"errors"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
)

// ErrorCode is a stable, non-secret classification suitable for mapping to
// the frozen Stage 2 management API error envelope.
type ErrorCode string

const (
	CodeInvalidBackendURL             ErrorCode = "invalid_backend_url"
	CodeValidationFailed              ErrorCode = "validation_failed"
	CodeProbeBusy                     ErrorCode = "probe_busy"
	CodeDestinationNotAllowed         ErrorCode = "destination_not_allowed"
	CodeProviderDetectionInconclusive ErrorCode = "provider_detection_inconclusive"
	CodeUpstreamUnreachable           ErrorCode = "upstream_unreachable"
	CodeUpstreamTLSError              ErrorCode = "upstream_tls_error"
	CodeUpstreamRedirectForbidden     ErrorCode = "upstream_redirect_forbidden"
	CodeUpstreamInvalidResponse       ErrorCode = "upstream_invalid_response"
	CodeUpstreamTimeout               ErrorCode = "upstream_timeout"
	CodeProbeCanceled                 ErrorCode = "probe_canceled"
)

// Error intentionally contains only bounded enums. In particular, it never
// wraps a network error or stores a URL, IP address, response, or credential.
type Error struct {
	code   ErrorCode
	reason catalog.HealthReasonCode
}

func (err *Error) Error() string {
	switch err.code {
	case CodeInvalidBackendURL:
		return "backend URL must already be canonical"
	case CodeValidationFailed:
		return "backend probe input is invalid"
	case CodeProbeBusy:
		return "backend probe capacity is exhausted"
	case CodeDestinationNotAllowed:
		return "backend destination is not allowed"
	case CodeProviderDetectionInconclusive:
		return "backend provider detection is inconclusive"
	case CodeUpstreamUnreachable:
		return "backend is unreachable"
	case CodeUpstreamTLSError:
		return "backend TLS verification failed"
	case CodeUpstreamRedirectForbidden:
		return "backend redirect is forbidden"
	case CodeUpstreamInvalidResponse:
		return "backend response is invalid"
	case CodeUpstreamTimeout:
		return "backend probe timed out"
	case CodeProbeCanceled:
		return "backend probe was canceled"
	default:
		return "backend probe failed"
	}
}

func (err *Error) Is(target error) bool {
	other, ok := target.(*Error)
	return ok && err.code == other.code
}

// CodeOf extracts the public management classification without exposing a
// lower-level cause.
func CodeOf(err error) (ErrorCode, bool) {
	var classified *Error
	if !errors.As(err, &classified) {
		return "", false
	}
	return classified.code, true
}

// HealthReasonOf returns the stable provider health reason attached to a hard
// health failure. Transport setup and validation errors have no health reason.
func HealthReasonOf(err error) (catalog.HealthReasonCode, bool) {
	var classified *Error
	if !errors.As(err, &classified) || classified.reason == "" {
		return "", false
	}
	return classified.reason, true
}

func newError(code ErrorCode) error {
	return &Error{code: code}
}

func newHealthError(code ErrorCode, reason provider.HealthReason) error {
	reasonCode, err := catalog.ParseHealthReasonCode(string(reason))
	if err != nil {
		reasonCode = catalog.ReasonInvalidResponse
	}
	return &Error{code: code, reason: reasonCode}
}

// ErrProbeBusy is returned without waiting when all eight process-wide probe
// permits are occupied.
var ErrProbeBusy = &Error{code: CodeProbeBusy}
