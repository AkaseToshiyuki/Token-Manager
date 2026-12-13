package backendservice

import (
	"context"
	"net/netip"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

// HealthCheckInput is the already-persisted, revision-bound connection view
// used by the active monitor. EffectiveProvider must be explicit; monitor
// checks never re-run provider detection.
type HealthCheckInput struct {
	BaseURL           string
	EffectiveProvider catalog.Provider
	BearerToken       []byte
	captureLoad       func(provider.RequestLoad)
}

// CheckHealthWithPermit checks health and optionally samples vLLM gauges.
// The caller owns the permit and publishes samples after revision checks.
func (prober *Prober) CheckHealthWithPermit(
	ctx context.Context,
	permit *ProbePermit,
	backendID string,
	input HealthCheckInput,
) (catalog.HealthProbeObservation, error) {
	if prober == nil || prober.now == nil || prober.coordinator == nil || ctx == nil {
		return catalog.HealthProbeObservation{}, newError(CodeValidationFailed)
	}
	kind, ok := providerKind(input.EffectiveProvider)
	if !ok || kind == provider.KindAuto || !validBorrowedBearer(input.BearerToken) {
		return catalog.HealthProbeObservation{}, newError(CodeValidationFailed)
	}
	canonical, err := upstreamhttp.CanonicalizeBaseURL(input.BaseURL)
	if err != nil || canonical != input.BaseURL {
		return catalog.HealthProbeObservation{}, newError(CodeInvalidBackendURL)
	}
	if !permit.claimFor(prober.coordinator, backendID) {
		return catalog.HealthProbeObservation{}, newError(CodeValidationFailed)
	}
	startedAt := prober.now()
	probeContext, cancel := context.WithTimeout(ctx, boundedCompositeDuration(prober.duration))
	defer cancel()
	if err := probeContext.Err(); err != nil {
		return catalog.HealthProbeObservation{}, mapContextError(err)
	}

	httpClient, err := upstreamhttp.New(probeContext, canonical, upstreamhttp.Options{
		AdditionalAllowedCIDRs: append([]netip.Prefix(nil), prober.additional...),
		Resolver:               prober.resolver,
		DialContext:            prober.dial,
	})
	if err != nil {
		return healthObservationFromSetupError(startedAt, prober.now(), err)
	}
	defer httpClient.CloseIdleConnections()
	client := newFixedProbeClient(httpClient, input.BearerToken)
	defer client.close()
	adapter, ok := provider.AdapterFor(kind)
	if !ok {
		return catalog.HealthProbeObservation{}, newError(CodeValidationFailed)
	}
	observation, err := adapter.CheckHealth(probeContext, client)
	if err != nil {
		return catalog.HealthProbeObservation{}, mapProviderError(err)
	}
	health, err := catalogHealthObservation(observation, boundedLatencyMillis(startedAt, prober.now()))
	if err == nil && health.Signal == catalog.ProbeSuccess && kind == provider.KindVLLM && input.captureLoad != nil {
		if load, ok := provider.VLLMLoad(probeContext, client); ok {
			input.captureLoad(load)
		}
	}
	return health, err
}

func healthObservationFromSetupError(
	startedAt time.Time,
	finishedAt time.Time,
	err error,
) (catalog.HealthProbeObservation, error) {
	code, ok := upstreamhttp.CodeOf(err)
	if !ok {
		return catalog.HealthProbeObservation{
			Signal: catalog.ProbeHardFailure, LatencyMillis: boundedLatencyMillis(startedAt, finishedAt),
			ReasonCode: catalog.ReasonTransportFailure,
		}, nil
	}
	switch code {
	case upstreamhttp.CodeCanceled:
		return catalog.HealthProbeObservation{}, newError(CodeProbeCanceled)
	case upstreamhttp.CodeTimeout:
		return catalog.HealthProbeObservation{
			Signal: catalog.ProbeHardFailure, LatencyMillis: boundedLatencyMillis(startedAt, finishedAt),
			ReasonCode: catalog.ReasonTimeout,
		}, nil
	case upstreamhttp.CodeInvalidBaseURL, upstreamhttp.CodeInvalidOptions, upstreamhttp.CodeInvalidRequest:
		return catalog.HealthProbeObservation{}, mapUpstreamError(err)
	default:
		return catalog.HealthProbeObservation{
			Signal: catalog.ProbeHardFailure, LatencyMillis: boundedLatencyMillis(startedAt, finishedAt),
			ReasonCode: catalog.ReasonTransportFailure,
		}, nil
	}
}

func catalogHealthObservation(
	observation provider.HealthObservation,
	latencyMillis int64,
) (catalog.HealthProbeObservation, error) {
	reason, err := catalog.ParseHealthReasonCode(string(observation.Reason))
	if err != nil {
		return catalog.HealthProbeObservation{}, newError(CodeUpstreamInvalidResponse)
	}
	var signal catalog.HealthProbeSignal
	switch observation.Signal {
	case provider.HealthSuccess:
		signal = catalog.ProbeSuccess
	case provider.HealthHardFailure:
		signal = catalog.ProbeHardFailure
	case provider.HealthSoftOverload:
		signal = catalog.ProbeSoftOverload
	default:
		return catalog.HealthProbeObservation{}, newError(CodeUpstreamInvalidResponse)
	}
	return catalog.HealthProbeObservation{Signal: signal, LatencyMillis: latencyMillis, ReasonCode: reason}, nil
}
