// Package upstreamhttp provides the only HTTP transport that provider probes
// should use. It treats administrator-configured upstream addresses as
// untrusted input and enforces destination policy at connection time.
package upstreamhttp

import "errors"

// ErrorCode is a stable, non-secret classification suitable for mapping to an
// admin API error. Error strings deliberately contain neither URLs nor causes.
type ErrorCode string

const (
	CodeInvalidBaseURL    ErrorCode = "invalid_base_url"
	CodeInvalidOptions    ErrorCode = "invalid_options"
	CodeInvalidRequest    ErrorCode = "invalid_request"
	CodeDestinationDenied ErrorCode = "destination_not_allowed"
	CodeResolveFailed     ErrorCode = "resolve_failed"
	CodeConnectFailed     ErrorCode = "connect_failed"
	CodeTLSFailed         ErrorCode = "tls_failed"
	CodeTimeout           ErrorCode = "timeout"
	CodeCanceled          ErrorCode = "canceled"
	CodeRedirectForbidden ErrorCode = "redirect_forbidden"
	CodeResponseTooLarge  ErrorCode = "response_too_large"
	CodeRequestFailed     ErrorCode = "request_failed"
)

// Error is intentionally cause-free. Returning a net/http or net/url cause
// would allow a future credential-bearing URL or internal address to escape
// through logs that print an error chain.
type Error struct {
	Code ErrorCode
}

func (err *Error) Error() string {
	switch err.Code {
	case CodeInvalidBaseURL:
		return "upstream base URL is invalid"
	case CodeInvalidOptions:
		return "upstream HTTP options are invalid"
	case CodeInvalidRequest:
		return "upstream probe request is invalid"
	case CodeDestinationDenied:
		return "upstream destination is not allowed"
	case CodeResolveFailed:
		return "upstream hostname resolution failed"
	case CodeConnectFailed:
		return "upstream connection failed"
	case CodeTLSFailed:
		return "upstream TLS verification failed"
	case CodeTimeout:
		return "upstream request timed out"
	case CodeCanceled:
		return "upstream request was canceled"
	case CodeRedirectForbidden:
		return "upstream redirect is forbidden"
	case CodeResponseTooLarge:
		return "upstream response exceeds the configured limit"
	default:
		return "upstream request failed"
	}
}

func newError(code ErrorCode) error { return &Error{Code: code} }

// CodeOf extracts a stable error code without exposing an implementation
// cause. The boolean is false for errors not produced by this package.
func CodeOf(err error) (ErrorCode, bool) {
	var classified *Error
	if !errors.As(err, &classified) {
		return "", false
	}
	return classified.Code, true
}
