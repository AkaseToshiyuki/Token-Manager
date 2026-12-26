package inference

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const meteringWriteTimeout = 2 * time.Second

type Meter interface {
	BeginRequest(context.Context, metering.BeginRequestInput) (metering.Request, error)
	BeginAttempt(context.Context, metering.BeginAttemptInput) (metering.Attempt, error)
	MarkFirstToken(context.Context, string, string, time.Time) error
	Finalize(context.Context, metering.FinalizeInput) error
}

type meterResult struct {
	status     metering.FinalStatus
	httpStatus int
	errorCode  string
}

type meterSession struct {
	service        *Service
	requestID      string
	previous       *metering.RetryAttempt
	attemptID      string
	stream         bool
	result         meterResult
	upstreamStatus *int
}

func (service *Service) beginMetering(
	ctx context.Context,
	principal apikey.Principal,
	dispatch catalog.DispatchModel,
	protocol metering.Protocol,
	endpoint metering.Endpoint,
	acceptedAt time.Time,
	stream bool,
	estimatedTokens int64,
) (*meterSession, error) {
	if service.meter == nil {
		return nil, nil
	}
	request, err := service.meter.BeginRequest(ctx, metering.BeginRequestInput{
		APIKeyID: principal.APIKeyID, APIKeyRevision: principal.Revision,
		Protocol: protocol, Endpoint: endpoint, LogicalModelID: dispatch.ID,
		Priority: principal.Priority, AcceptedAt: acceptedAt, QuotaReservedTokens: estimatedTokens,
	})
	if err != nil {
		if !errors.Is(err, metering.ErrMoneyBudget) {
			service.reportMeteringError(err)
		}
		return nil, err
	}
	return &meterSession{service: service, requestID: request.ID, stream: stream}, nil
}

func (session *meterSession) beginAttempt(ctx context.Context, target catalog.DispatchTarget) error {
	if session == nil {
		return nil
	}
	attempt, err := session.service.meter.BeginAttempt(ctx, metering.BeginAttemptInput{
		Previous: session.previous, RequestID: session.requestID, BackendID: target.BackendID,
		BackendRevision: target.BackendRevision, PhysicalModelID: target.PhysicalModelID,
	})
	if err != nil {
		session.service.reportMeteringError(err)
		return err
	}
	session.attemptID = attempt.ID
	session.previous = nil
	session.upstreamStatus = nil
	return nil
}

func (session *meterSession) errorWriter(delegate protocolErrorWriter) protocolErrorWriter {
	if session == nil {
		return delegate
	}
	return func(response http.ResponseWriter, request *http.Request, status int, code, message string) {
		session.result = meterResult{status: metering.StatusFailed, httpStatus: status, errorCode: code}
		delegate(response, request, status, code, message)
	}
}

func (session *meterSession) finalize(
	request *http.Request,
	forwarded responseObservation,
	operationErr error,
	completedAt time.Time,
) {
	if session == nil {
		return
	}
	result := session.result
	if operationErr == nil && forwarded.Completed {
		result = meterResult{status: metering.StatusSucceeded, httpStatus: http.StatusOK}
	} else if request.Context().Err() != nil {
		result = meterResult{status: metering.StatusCanceled, httpStatus: 499, errorCode: "client_canceled"}
	} else if result.status == "" {
		result = meterResult{status: metering.StatusFailed, httpStatus: http.StatusInternalServerError, errorCode: meteringErrorCode(operationErr, forwarded.Started)}
		if forwarded.Started {
			result.httpStatus = http.StatusOK
		}
	}
	input := metering.FinalizeInput{
		Previous:  session.previous,
		RequestID: session.requestID, AttemptID: session.attemptID, Status: result.status,
		HTTPStatus: result.httpStatus, UpstreamStatus: session.upstreamStatus,
		ErrorCode: result.errorCode, CompletedAt: completedAt,
		TimingAccuracy: metering.TimingUnknown,
	}
	if !forwarded.FirstTokenAt.IsZero() {
		first := forwarded.FirstTokenAt
		input.FirstTokenAt = &first
		input.LastTokenAt = &forwarded.LastTokenAt
		if session.stream {
			input.TimingAccuracy = metering.TimingExact
		} else {
			input.TimingAccuracy = metering.TimingApproximate
		}
	}
	if forwarded.UsageObserved {
		input.Usage = &metering.Usage{
			InputTokens: forwarded.InputTokens, OutputTokens: forwarded.OutputTokens,
			CachedInputTokens: forwarded.CachedInputTokens,
			Source:            metering.UsageUpstream, Accuracy: metering.UsageExact,
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), meteringWriteTimeout)
	defer cancel()
	if err := session.service.meter.Finalize(ctx, input); err != nil {
		session.service.reportMeteringError(err)
	}
}

func meteringErrorCode(err error, responseStarted bool) string {
	var inputErr *upstreamInputError
	if errors.As(err, &inputErr) {
		return inputErr.code
	}
	switch {
	case errors.Is(err, errUpstreamOverloaded):
		return "upstream_overloaded"
	case errors.Is(err, errUpstreamRejected):
		return "upstream_rejected_request"
	case errors.Is(err, errInvalidUpstreamResponse), errors.Is(err, errUpstreamFailed):
		return "upstream_error"
	case errors.Is(err, catalog.ErrBackendNotEnabled), errors.Is(err, catalog.ErrStaleProbeResult):
		return "credential_unavailable"
	}
	if code, ok := upstreamhttp.CodeOf(err); ok {
		switch code {
		case upstreamhttp.CodeCanceled:
			return "upstream_canceled"
		case upstreamhttp.CodeTimeout:
			return "upstream_timeout"
		default:
			return "upstream_error"
		}
	}
	if responseStarted {
		return "response_write_failed"
	}
	return "internal_error"
}

func (service *Service) reportMeteringError(err error) {
	if service != nil && service.onMeteringError != nil && err != nil {
		service.onMeteringError(err)
	}
}

func (service *Service) ModelStats(ctx context.Context, key, model string) (metering.ModelStats, error) {
	reader, ok := service.meter.(interface {
		ModelStats(context.Context, string, string) (metering.ModelStats, error)
	})
	if !ok {
		return metering.ModelStats{}, errors.New("statistics unavailable")
	}
	return reader.ModelStats(ctx, key, model)
}
