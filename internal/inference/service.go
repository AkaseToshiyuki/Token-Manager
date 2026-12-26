// Package inference connects authenticated protocol requests to live Catalog
// targets, process-local scheduling, and the constrained upstream transport.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/quota"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/server"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const maximumInferenceDuration = 10 * time.Minute

type Catalog interface {
	GetDispatchModel(context.Context, string, []string) (catalog.DispatchModel, error)
	WithEnabledCredentialAtRevision(
		context.Context,
		string,
		int64,
		func(catalog.CredentialType, []byte) error,
	) error
}

type Options struct {
	ClaudeWebSearchPort    uint16
	Logger                 *slog.Logger
	MetricsBackendIDs      []string
	AdditionalAllowedCIDRs []netip.Prefix
	Resolver               upstreamhttp.Resolver
	DialContext            upstreamhttp.DialContextFunc
	Meter                  Meter
	Limiter                *quota.Limiter
	OnMeteringError        func(error)
	OnHealthError          func(error)
}

type Service struct {
	claudeSearch      *localSearch
	logger            *slog.Logger
	metricsBackendIDs []string
	catalog           Catalog
	broker            *scheduler.Broker
	inflight          *InflightTracker
	additional        []netip.Prefix
	resolver          upstreamhttp.Resolver
	dial              upstreamhttp.DialContextFunc
	now               func() time.Time
	meter             Meter
	quota             *quota.Limiter
	onMeteringError   func(error)
	onHealthError     func(error)
	requestTimeout    time.Duration
}

// Inflight returns the live in-flight request tracker for the management
// dashboard. The tracker follows the same delivery-time口径 as the final
// TTFT/TPS observations and never exposes prompts or credentials.
func (service *Service) Inflight() *InflightTracker {
	if service == nil {
		return nil
	}
	return service.inflight
}

type upstreamBodyBuilder func(catalog.DispatchTarget) ([]byte, error)
type upstreamResponseForwarder func(
	http.ResponseWriter,
	upstreamhttp.StreamingResponse,
	string,
	func() time.Time,
	*InflightRecord,
) (responseObservation, error)
type protocolErrorWriter func(http.ResponseWriter, *http.Request, int, string, string)

func NewService(modelCatalog Catalog, broker *scheduler.Broker, options Options) (*Service, error) {
	if modelCatalog == nil || broker == nil {
		return nil, errors.New("inference dependencies are required")
	}
	additional := make([]netip.Prefix, len(options.AdditionalAllowedCIDRs))
	for index, prefix := range options.AdditionalAllowedCIDRs {
		if !prefix.IsValid() || prefix.Addr().Is4In6() {
			return nil, errors.New("inference destination prefix is invalid")
		}
		additional[index] = prefix.Masked()
	}
	limiter := options.Limiter
	if limiter == nil {
		limiter = quota.NewLimiter(nil)
	}
	return &Service{
		claudeSearch:      newLocalSearch(options.ClaudeWebSearchPort),
		logger:            options.Logger,
		metricsBackendIDs: append([]string(nil), options.MetricsBackendIDs...),
		catalog:           modelCatalog, broker: broker, inflight: NewInflightTracker(), additional: additional,
		resolver: options.Resolver, dial: options.DialContext, now: time.Now,
		meter: options.Meter, quota: limiter, onMeteringError: options.OnMeteringError, onHealthError: options.OnHealthError,
		requestTimeout: maximumInferenceDuration,
	}, nil
}

func (service *Service) requestFailure(r *http.Request, err error, fallback string) (int, string, string) {
	var size *requestSizeError
	if errors.As(err, &size) {
		return service.sizeFailure(r, size)
	}
	return http.StatusBadRequest, "validation_failed", fallback
}

func (service *Service) sizeFailure(r *http.Request, size *requestSizeError) (int, string, string) {
	if service.logger != nil {
		service.logger.WarnContext(r.Context(), "inference request too large", "request_id", server.RequestID(r.Context()), "stage", size.stage, "bytes", size.size, "limit_bytes", size.limit)
	}
	limit := strconv.FormatInt(size.limit>>20, 10) + " MiB"
	message := "The request exceeds the " + limit + " limit."
	if size.stage == "rewrite" {
		message = "The translated request exceeds the " + limit + " limit. Shorten the conversation or tool results."
	}
	return http.StatusRequestEntityTooLarge, "request_too_large", message
}

// ServeChat handles one already-authenticated OpenAI request. The caller must
// authenticate and check scope before invoking it; this method then owns the
// first body read, live ACL resolution, lease, upstream, and response.
func (service *Service) ServeChat(
	response http.ResponseWriter,
	request *http.Request,
	principal apikey.Principal,
) {
	response.Header().Set("Cache-Control", "no-store")
	if service == nil || service.catalog == nil || service.broker == nil || service.quota == nil || service.now == nil {
		writeChatError(response, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
		return
	}
	acceptedAt := service.now()
	parsed, raw, estimatedWork, err := readChatRequest(request)
	if err != nil {
		status, code, message := service.requestFailure(request, err, "The Chat Completions request is invalid or unsupported.")
		writeChatError(response, status, code, message)
		return
	}
	clear(raw)
	service.proxyInference(
		response, request, principal, parsed.Model, estimatedWork, estimatedChatTokens(parsed, len(raw)), acceptedAt,
		metering.ProtocolOpenAI, metering.EndpointChatCompletions, parsed.Stream, parsed.usesTools(), &parsed, sessionAffinity(request, principal.APIKeyID, parsed),
		func(target catalog.DispatchTarget) ([]byte, error) {
			return rewriteThinkingChat(parsed, target, request.UserAgent())
		},
		func(response http.ResponseWriter, upstream upstreamhttp.StreamingResponse, logicalModel string, now func() time.Time, track *InflightRecord) (responseObservation, error) {
			exposeUsage := parsed.StreamOptions != nil && parsed.StreamOptions.IncludeUsage
			return forwardChatResponse(response, upstream, parsed.Stream, exposeUsage, logicalModel, now, track)
		},
		func(response http.ResponseWriter, _ *http.Request, status int, code, message string) {
			writeChatError(response, status, code, message)
		},
	)
}

func (service *Service) proxyInference(
	response http.ResponseWriter,
	request *http.Request,
	principal apikey.Principal,
	logicalModel string,
	estimatedWork float64,
	estimate tokenEstimate,
	acceptedAt time.Time,
	protocol metering.Protocol,
	endpoint metering.Endpoint,
	stream, tools bool, chat *chatRequest, affinity string,
	buildBody upstreamBodyBuilder,
	forward upstreamResponseForwarder,
	writeError protocolErrorWriter,
) {
	policy := service.broker.Policy()
	waitBudget := time.Duration(policy.TimeoutSeconds) * time.Second
	if service.requestTimeout < maximumInferenceDuration {
		waitBudget = min(waitBudget, service.requestTimeout)
	}
	queue := &queueWriter{ResponseWriter: response}
	response = queue
	ctx, cancel := context.WithTimeout(request.Context(), waitBudget)
	defer cancel()
	stopWriteCancellation := server.InterruptResponseOnCancel(response, ctx)
	defer stopWriteCancellation()
	protocolError := writeError
	writeError = func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		// A timed-out operation must stop, but an untouched healthy client
		// still needs the established JSON error contract. Stop the operation
		// callback before installing a separate, short error-write budget.
		stopWriteCancellation()
		if r.Context().Err() != nil {
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second))
		if code == "image_limit_exceeded" {
			message += " This request contains " + strconv.Itoa(chat.media.imageCount) + " images including history."
		}
		if queue.committed {
			queue.fail(endpoint, code, message)
			return
		}
		protocolError(w, r, status, code, message)
	}
	caps := []string{"chat_completions"}
	if stream {
		caps = append(caps, "streaming")
	}
	if tools {
		caps = append(caps, "tool_calling")
	}
	projected := false
	var liveTargets []catalog.DispatchTarget
	resolve := func(initial bool) (catalog.DispatchModel, error) {
		model, err := service.catalog.GetDispatchModel(ctx, logicalModel, principal.ModelGrants)
		if err != nil {
			return model, err
		}
		liveTargets = model.Targets
		// A queue refresh must not send projected history to a different family.
		if projected && !deepSeekHistoryPool(model) {
			return model, catalog.ErrVisionUnavailable
		}
		input := catalog.RouteRequest{ImageCount: chat.media.imageCount, VideoCount: chat.media.videos, KeyGroup: principal.GroupID, Capabilities: caps, KeyID: principal.APIKeyID, Protocol: string(protocol), Endpoint: string(endpoint), EstimatedTokens: estimate.total()}
		filtered, _, err := model.ResolveRules(input)
		if initial && errors.Is(err, catalog.ErrVisionUnavailable) && endpoint == metering.EndpointChatCompletions &&
			deepSeekHistoryPool(model) && isDSH(request.UserAgent()) {
			if next, ok := projectDeepSeekHistory(chat); ok {
				projected = true
				estimate = next
				estimatedWork = estimate.work()
				input.ImageCount = 0
				input.EstimatedTokens = estimate.total()
				filtered, _, err = model.ResolveRules(input)
			}
		}
		return filtered, err
	}
	dispatch, err := resolve(true)
	if err != nil {
		service.writeCatalogError(response, request, err, writeError)
		return
	}
	// Only the broker can atomically grant both physical and per-key slots.
	// Token and request budgets remain reserved at admission.
	limits := principal.Limits
	limit := 0
	if limits.MaxConcurrency != nil {
		limit = int(*limits.MaxConcurrency)
		limits.MaxConcurrency = nil
	}
	admission := queue.admission(request, stream, protocol, limit, policy)
	reservation, err := service.quota.Admit(ctx, principal.APIKeyID, limits, estimate.total(), acceptedAt)
	if err != nil {
		service.writeQuotaError(response, request, err, writeError)
		return
	}
	var forwarded responseObservation
	var dispatched bool
	defer func() {
		actualTokens := int64(0)
		if dispatched {
			actualTokens = estimate.total()
		}
		if forwarded.UsageObserved && forwarded.InputTokens >= 0 && forwarded.OutputTokens >= 0 &&
			forwarded.InputTokens <= math.MaxInt64-forwarded.OutputTokens {
			actualTokens = forwarded.InputTokens + forwarded.OutputTokens
		}
		reservation.Complete(actualTokens)
	}()
	meterSession, err := service.beginMetering(ctx, principal, dispatch, protocol, endpoint, acceptedAt, stream, estimate.total())
	if err != nil {
		if errors.Is(err, metering.ErrMoneyBudget) {
			writeError(response, request, 429, "monetary_budget_exceeded", "Monthly monetary budget exceeded.")
			return
		}
		writeError(response, request, http.StatusInternalServerError, "internal_error", "TokenManager could not record the request.")
		return
	}
	writeError = meterSession.errorWriter(writeError)
	var operationErr error
	defer func() { meterSession.finalize(request, forwarded, operationErr, service.now()) }()
	failedBackend := ""
	var switchEvent *FailoverStatus
	finishSwitch := func() {
		if switchEvent == nil {
			return
		}
		status := "failed"
		if operationErr == nil && forwarded.Completed {
			status = "succeeded"
		} else if request.Context().Err() != nil {
			status = "canceled"
		}
		service.inflight.updateFailover(switchEvent, "", status, service.now())
	}

	defer finishSwitch()
	for {
		waitCtx := ctx
		if failedBackend != "" {
			var cancelWait context.CancelFunc
			waitCtx, cancelWait = context.WithTimeout(ctx, min(waitBudget, alternateWaitLimit))
			defer cancelWait()
			admission.Interval = min(admission.Interval, alternateHeartbeat)
		}
		var lease *scheduler.Lease
		var target catalog.DispatchTarget
		for {
			candidates := eligibleCandidates(dispatch, failedBackend)
			if len(candidates) == 0 {
				service.writeProxyError(response, request, operationErr, writeError)
				return
			}
			lease, err = service.broker.AcquireWithQueue(waitCtx, candidates, estimatedWork, principal.Priority, principal.APIKeyID, affinity, admission)
			if err != nil {
				if errors.Is(err, errClientWrite) {
					operationErr = err
					return
				}
				if errors.Is(err, scheduler.ErrKeyFull) {
					service.writeQuotaError(response, request, &quota.ExceededError{Kind: quota.KindConcurrency, RetryAfter: time.Second}, writeError)
					return
				}
				if errors.Is(err, scheduler.ErrQueueFull) {
					response.Header().Set("Retry-After", "1")
					writeError(response, request, http.StatusTooManyRequests, "queue_full", "The inference queue is currently full.")
					return
				}
				if errors.Is(err, context.Canceled) && request.Context().Err() != nil {
					return
				}
				if errors.Is(err, context.DeadlineExceeded) {
					writeError(response, request, http.StatusGatewayTimeout, "queue_timeout", "The request did not receive model capacity before the deadline.")
					return
				}
				service.writeDispatchError(response, request, err, writeError)
				return
			}
			if (lease.Queued() || failedBackend != "") && !server.RecheckQueued(ctx, request, principal) {
				lease.Release()
				writeError(response, request, 403, "queue_access_changed", "Access changed while waiting. Submit a new request.")
				return
			}
			refreshed, refreshErr := resolve(false)
			if refreshErr != nil {
				lease.Release()
				service.writeCatalogError(response, request, refreshErr, writeError)
				return
			}
			candidate := lease.Candidate()
			var current bool
			if refreshed.ID == candidate.LogicalModelID && refreshed.Revision == candidate.LogicalModelRevision {
				target, current = dispatchTargetForLease(refreshed.Targets, candidate)
			}
			if current {
				dispatch = refreshed
				break
			}
			lease.Release()
			dispatch = refreshed
		}
		defer lease.Release()
		if failedBackend == "" {
			// Start one execution budget, shared by any failover attempt.
			stopWriteCancellation()
			cancel()
			ctx, cancel = context.WithTimeout(request.Context(), service.requestTimeout)
			defer cancel()
			stopWriteCancellation = server.InterruptResponseOnCancel(response, ctx)
			defer stopWriteCancellation()
		}
		// A request waiting for its alternate must not count as running on the failed target.
		track := service.inflight.Start(principal.APIKeyID, dispatch.ID, principal.Priority, estimate.input, service.now())
		defer service.inflight.Finish(track.ID())
		if track != nil {
			track.mu.Lock()
			track.observeProgress = lease.ObserveOutput
			track.mu.Unlock()
		}
		track.ObserveTarget(target.BackendID)
		if from := lease.PreviousBackend(); switchEvent == nil && from != "" && from != target.BackendID &&
			!slices.ContainsFunc(liveTargets, func(t catalog.DispatchTarget) bool { return t.BackendID == from }) {
			// The old backend was already unavailable before this turn. A request
			// filtered only by media, tools or policy is not a failover.
			switchEvent = service.inflight.startFailover(dispatch.ID, from, service.now())
		}
		if switchEvent != nil {
			service.inflight.updateFailover(switchEvent, target.BackendID, "switching", service.now())
		}
		upstreamBody, err := buildBody(target)
		if err != nil {
			lease.Release()
			var size *requestSizeError
			if errors.As(err, &size) {
				status, code, message := service.sizeFailure(request, size)
				writeError(response, request, status, code, message)
				return
			}
			if service.logger != nil {
				service.logger.ErrorContext(request.Context(), "inference request encoding failed", "request_id", server.RequestID(request.Context()), "stage", "rewrite", "content_length", request.ContentLength)
			}
			writeError(response, request, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
			return
		}
		canSwitch := failedBackend == "" && slices.ContainsFunc(dispatch.Targets, func(other catalog.DispatchTarget) bool {
			return other.BackendID != target.BackendID
		})
		operationErr = nil
		forwarded = responseObservation{}
		attemptStarted := false
		upstreamStatus := 0
		startedAt := service.now()
		credentialErr := service.catalog.WithEnabledCredentialAtRevision(
			ctx, target.BackendID, target.BackendRevision,
			func(credentialType catalog.CredentialType, credential []byte) error {
				if err := meterSession.beginAttempt(ctx, target); err != nil {
					operationErr = err
					return err
				}
				attemptStarted = true
				dispatched = true
				client, err := upstreamhttp.New(ctx, target.BaseURL, upstreamhttp.Options{
					AdditionalAllowedCIDRs: append([]netip.Prefix(nil), service.additional...),
					Resolver:               service.resolver, DialContext: service.dial,
				})
				if err != nil {
					operationErr = err
					return err
				}
				defer client.CloseIdleConnections()
				var bearer []byte
				if credentialType == catalog.CredentialBearer {
					bearer = credential
				}
				var forwardErr error
				transportErr := client.PostStream(ctx, upstreamhttp.StreamingRequest{
					Path: "/v1/chat/completions", BearerToken: bearer, JSONBody: upstreamBody,
				}, func(upstream upstreamhttp.StreamingResponse) error {
					status := upstream.StatusCode
					upstreamStatus = status
					if meterSession != nil {
						meterSession.upstreamStatus = &status
					}
					if (canSwitch || failedBackend != "") && status == http.StatusOK {
						upstream.Body = failoverStream{Reader: upstream.Body, continuousUsage: target.Provider == catalog.ProviderVLLM}
					}
					forwarded, forwardErr = forward(clientResponseWriter{response}, upstream, dispatch.Name, service.now, track)
					// A cumulative vLLM sample on an interrupted stream is not a
					// final usage receipt. Keep the existing unknown-usage fallback.
					if chat.Stream && target.Provider == catalog.ProviderVLLM && forwardErr != nil && !forwarded.usageSummary {
						forwarded.UsageObserved = false
					}
					return forwardErr
				})
				if forwardErr != nil {
					operationErr = forwardErr
				} else {
					operationErr = transportErr
				}
				return operationErr
			},
		)
		clear(upstreamBody)
		if operationErr == nil && credentialErr != nil {
			operationErr = credentialErr
		}

		if !attemptStarted || request.Context().Err() != nil || errors.Is(operationErr, errClientWrite) {
			lease.Release()
		} else {
			obs := scheduler.Observation{Success: operationErr == nil && forwarded.Completed,
				SkipTiming: !stream || forwarded.FirstTokenAt.IsZero()}
			if !obs.SkipTiming {
				obs.TimeToFirstToken = max(0, forwarded.FirstTokenAt.Sub(startedAt))
				if duration := forwarded.LastTokenAt.Sub(forwarded.FirstTokenAt); duration > 0 && forwarded.UsageObserved {
					obs.OutputTokens = forwarded.OutputTokens
					obs.GenerationDuration = duration
				}
			}
			_ = lease.Complete(obs)
		}
		if operationErr == nil {
			return
		}
		transportFailure := transientTransportFailure(operationErr, upstreamStatus)
		if attemptStarted && ctx.Err() == nil && !errors.Is(operationErr, errClientWrite) {
			if recorder, ok := service.catalog.(interface {
				RecordDispatchFailure(context.Context, string, int64, catalog.HealthReasonCode) error
			}); ok {
				var reason catalog.HealthReasonCode
				switch {
				case upstreamStatus == 429:
					reason = catalog.ReasonOverloaded
				case upstreamStatus >= 500:
					reason = catalog.ReasonUnexpectedStatus
				case transportFailure:
					reason = catalog.ReasonTransportFailure
				}
				if reason != "" {
					if err := recorder.RecordDispatchFailure(ctx, target.BackendID, target.BackendRevision, reason); err != nil && service.onHealthError != nil && ctx.Err() == nil {
						service.onHealthError(err)
					}
				}
			}
		}
		if forwarded.Started {
			return
		}
		retryable := upstreamStatus == 429 || upstreamStatus >= 500 || transportFailure
		if canSwitch && attemptStarted && retryable && ctx.Err() == nil && !forwarded.UsageObserved && !errors.Is(operationErr, errClientWrite) {
			service.inflight.Finish(track.ID())
			failedBackend = target.BackendID
			finishSwitch()
			switchEvent = service.inflight.startFailover(dispatch.ID, failedBackend, service.now())
			if meterSession != nil {
				meterSession.previous = &metering.RetryAttempt{ID: meterSession.attemptID, CompletedAt: service.now(), ErrorCode: meteringErrorCode(operationErr, false), UpstreamStatus: meterSession.upstreamStatus}
			}
			continue
		}
		service.writeProxyError(response, request, operationErr, writeError)
		return
	}
}

func (service *Service) writeQuotaError(
	response http.ResponseWriter,
	request *http.Request,
	err error,
	writeError protocolErrorWriter,
) {
	if errors.Is(err, context.Canceled) && request.Context().Err() != nil {
		return
	}
	var exceeded *quota.ExceededError
	if !errors.As(err, &exceeded) {
		writeError(response, request, http.StatusInternalServerError, "quota_unavailable", "TokenManager could not verify the API Key usage limit.")
		return
	}
	seconds := max(int64(1), int64((exceeded.RetryAfter+time.Second-1)/time.Second))
	response.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	code := "usage_limit_exceeded"
	switch exceeded.Kind {
	case quota.KindConcurrency:
		code = "concurrency_limit_exceeded"
	case quota.KindRPM:
		code = "request_rate_limit_exceeded"
	case quota.KindTPM:
		code = "token_rate_limit_exceeded"
	case quota.KindDaily:
		code = "daily_token_limit_exceeded"
	case quota.KindMonthly:
		code = "monthly_token_limit_exceeded"
	}
	writeError(response, request, http.StatusTooManyRequests, code, "The API Key usage limit has been reached.")
}

func (service *Service) writeCatalogError(
	response http.ResponseWriter,
	request *http.Request,
	err error,
	writeError protocolErrorWriter,
) {
	if errors.Is(err, context.Canceled) && request.Context().Err() != nil {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		writeError(response, request, http.StatusGatewayTimeout, "request_timeout", "The request did not complete before the deadline.")
		return
	}
	service.writeDispatchError(response, request, err, writeError)
}

func schedulerCandidates(dispatch catalog.DispatchModel) []scheduler.Candidate {
	candidates := make([]scheduler.Candidate, len(dispatch.Targets))
	for index, target := range dispatch.Targets {
		candidates[index] = scheduler.Candidate{
			LogicalModelID: dispatch.ID, LogicalModelRevision: dispatch.Revision,
			TargetID: target.PhysicalModelID, BackendID: target.BackendID,
			BackendRevision: target.BackendRevision, Weight: target.Weight,
			MaxConcurrency: target.MaxConcurrency, AutoConcurrency: target.AutoConcurrency,
		}
	}
	return candidates
}

func dispatchTargetForLease(targets []catalog.DispatchTarget, candidate scheduler.Candidate) (catalog.DispatchTarget, bool) {
	for _, target := range targets {
		if target.PhysicalModelID == candidate.TargetID && target.BackendID == candidate.BackendID &&
			target.BackendRevision == candidate.BackendRevision && (!target.AutoConcurrency || (candidate.AutoConcurrency && candidate.MaxConcurrency <= target.MaxConcurrency)) {
			return target, true
		}
	}
	return catalog.DispatchTarget{}, false
}

func (service *Service) writeDispatchError(
	response http.ResponseWriter,
	request *http.Request,
	err error,
	writeError protocolErrorWriter,
) {
	switch {
	case errors.Is(err, catalog.ErrVideoLimit):
		writeError(response, request, 400, "video_limit_exceeded", "Video count exceeds the per-request limit for eligible targets.")
	case errors.Is(err, catalog.ErrVideoUnavailable):
		writeError(response, request, 400, "video_unavailable", "No eligible model target accepts this video input.")
	case errors.Is(err, catalog.ErrVisionUnavailable):
		writeError(response, request, http.StatusBadRequest, "vision_unavailable", "No available target for this model accepts image input.")
	case errors.Is(err, catalog.ErrLogicalModelNotFound):
		writeError(response, request, http.StatusNotFound, "logical_model_not_found", "The requested model does not exist or is not accessible.")
	case errors.Is(err, catalog.ErrLogicalModelUnavailable), errors.Is(err, catalog.ErrBackendNotEnabled),
		errors.Is(err, catalog.ErrStaleProbeResult), errors.Is(err, scheduler.ErrNoCandidates):
		response.Header().Set("Retry-After", "1")
		writeError(response, request, http.StatusServiceUnavailable, "model_unavailable", "The requested model has no available target.")
	default:
		writeError(response, request, http.StatusInternalServerError, "internal_error", "TokenManager could not complete the request.")
	}
}

func (service *Service) writeProxyError(
	response http.ResponseWriter,
	request *http.Request,
	err error,
	writeError protocolErrorWriter,
) {
	if errors.Is(err, errUpstreamOverloaded) {
		response.Header().Set("Retry-After", "1")
		writeError(response, request, http.StatusTooManyRequests, "upstream_overloaded", "The selected model target is overloaded.")
		return
	}
	var inputErr *upstreamInputError
	if errors.As(err, &inputErr) {
		writeError(response, request, inputErr.status, inputErr.code, inputErr.message)
		return
	}
	if errors.Is(err, errUpstreamRejected) {
		writeError(response, request, http.StatusBadGateway, "upstream_rejected_request", "The model target rejected the translated request.")
		return
	}
	if errors.Is(err, errInvalidUpstreamResponse) || errors.Is(err, errUpstreamFailed) {
		writeError(response, request, http.StatusBadGateway, "upstream_error", "The model target returned an invalid response.")
		return
	}
	if code, ok := upstreamhttp.CodeOf(err); ok {
		switch code {
		case upstreamhttp.CodeCanceled:
			if request.Context().Err() != nil {
				return
			}
			writeError(response, request, http.StatusBadGateway, "upstream_canceled", "The model target canceled the request.")
		case upstreamhttp.CodeTimeout:
			writeError(response, request, http.StatusGatewayTimeout, "upstream_timeout", "The model target did not respond before the deadline.")
		default:
			writeError(response, request, http.StatusBadGateway, "upstream_error", "The model target could not complete the request.")
		}
		return
	}
	service.writeDispatchError(response, request, err, writeError)
}

func writeChatError(response http.ResponseWriter, status int, code, message string) {
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("Cache-Control", "no-store")
	response.WriteHeader(status)
	_ = jsonEncode(response, map[string]any{
		"error": map[string]any{
			"message": message, "type": chatErrorType(status), "param": nil, "code": code,
		},
	})
}

func chatErrorType(status int) string {
	if status == http.StatusTooManyRequests {
		return "rate_limit_error"
	}
	if status >= http.StatusInternalServerError {
		return "server_error"
	}
	return "invalid_request_error"
}

func jsonEncode(response http.ResponseWriter, value any) error {
	encoder := json.NewEncoder(response)
	encoder.SetEscapeHTML(true)
	return encoder.Encode(value)
}
