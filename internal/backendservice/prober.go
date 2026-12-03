// Package backendservice safely orchestrates bounded provider detection,
// health checking, and complete model discovery. It performs all network work
// before callers begin a catalog transaction.
package backendservice

import (
	"context"
	"net/netip"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

const (
	MaxCompositeProbeDuration = 20 * time.Second
	MaxConcurrentProbes       = 8
	MaxAdditionalCIDRs        = 128
	maxBearerTokenBytes       = 4096
)

// Options contains immutable process configuration and narrow test seams.
// AdditionalAllowedCIDRs is copied at construction and for each HTTP client.
type Options struct {
	AdditionalAllowedCIDRs []netip.Prefix
	Resolver               upstreamhttp.Resolver
	DialContext            upstreamhttp.DialContextFunc
	Coordinator            *Coordinator
}

// ProbeInput is borrowed for the duration of Probe. BearerToken is never
// retained, copied, cleared, logged, or returned; ownership stays with the
// caller (normally catalog.Repository.WithCredential).
type ProbeInput struct {
	BaseURL               string
	ConfiguredProvider    catalog.Provider
	BearerToken           []byte
	CollectManualEvidence bool
}

// ProbeResult contains only bounded, parsed data. Snapshot can be passed to a
// catalog verified create/update after the caller rechecks its revision.
type ProbeResult struct {
	Snapshot  catalog.VerifiedProbeSnapshot
	Selection provider.Selection
}

// Prober is safe for concurrent use. Every Probe builds and closes a fresh
// upstream transport, so no connection can survive a configuration revision.
type Prober struct {
	additional  []netip.Prefix
	resolver    upstreamhttp.Resolver
	dial        upstreamhttp.DialContextFunc
	coordinator *Coordinator
	now         func() time.Time
	duration    time.Duration
}

func NewProber(options Options) (*Prober, error) {
	if len(options.AdditionalAllowedCIDRs) > MaxAdditionalCIDRs {
		return nil, newError(CodeValidationFailed)
	}
	additional := make([]netip.Prefix, len(options.AdditionalAllowedCIDRs))
	for index, prefix := range options.AdditionalAllowedCIDRs {
		if !prefix.IsValid() || prefix.Addr().Is4In6() {
			return nil, newError(CodeValidationFailed)
		}
		additional[index] = prefix.Masked()
	}
	coordinator := options.Coordinator
	if coordinator == nil {
		coordinator = ProcessCoordinator()
	}
	if coordinator.state == nil {
		return nil, newError(CodeValidationFailed)
	}
	return &Prober{
		additional:  additional,
		resolver:    options.Resolver,
		dial:        options.DialContext,
		coordinator: coordinator,
		now:         time.Now,
		duration:    MaxCompositeProbeDuration,
	}, nil
}

// Probe performs a complete provider/health/models observation. The process-
// wide permit is deliberately non-blocking; management HTTP can map a miss to
// 429 without accumulating another queue.
func (prober *Prober) Probe(ctx context.Context, input ProbeInput) (ProbeResult, error) {
	return prober.probe(ctx, nil, "", input)
}

// ProbeWithPermit performs network work under a Backend-bound permit already
// acquired before the durable BeginProbe transaction. It never releases the
// permit; the owner must hold it through result persistence and then Release.
func (prober *Prober) ProbeWithPermit(
	ctx context.Context,
	permit *ProbePermit,
	backendID string,
	input ProbeInput,
) (ProbeResult, error) {
	return prober.probe(ctx, permit, backendID, input)
}

func (prober *Prober) probe(
	ctx context.Context,
	permit *ProbePermit,
	backendID string,
	input ProbeInput,
) (ProbeResult, error) {
	if prober == nil || prober.now == nil || prober.coordinator == nil || ctx == nil {
		return ProbeResult{}, newError(CodeValidationFailed)
	}
	startedAt := prober.now()
	probeContext, cancel := context.WithTimeout(ctx, boundedCompositeDuration(prober.duration))
	defer cancel()

	configuredKind, ok := providerKind(input.ConfiguredProvider)
	if !ok || !validBorrowedBearer(input.BearerToken) {
		return ProbeResult{}, newError(CodeValidationFailed)
	}
	if err := probeContext.Err(); err != nil {
		return ProbeResult{}, mapContextError(err)
	}
	canonical, err := upstreamhttp.CanonicalizeBaseURL(input.BaseURL)
	if err != nil || canonical != input.BaseURL {
		return ProbeResult{}, newError(CodeInvalidBackendURL)
	}
	if permit == nil {
		acquired, err := prober.coordinator.TryAcquire()
		if err != nil {
			return ProbeResult{}, err
		}
		permit = acquired
		defer permit.Release()
	} else if !permit.claimFor(prober.coordinator, backendID) {
		return ProbeResult{}, newError(CodeValidationFailed)
	}

	httpClient, err := upstreamhttp.New(probeContext, canonical, upstreamhttp.Options{
		AdditionalAllowedCIDRs: append([]netip.Prefix(nil), prober.additional...),
		Resolver:               prober.resolver,
		DialContext:            prober.dial,
	})
	if err != nil {
		return ProbeResult{}, mapUpstreamError(err)
	}
	defer httpClient.CloseIdleConnections()
	client := newFixedProbeClient(httpClient, input.BearerToken)
	defer client.close()

	selection, adapter, confidence, err := selectAdapter(probeContext, client, configuredKind)
	if err != nil {
		return ProbeResult{}, mapProviderError(err)
	}
	observation, err := adapter.CheckHealth(probeContext, client)
	if err != nil {
		return ProbeResult{}, mapProviderError(err)
	}
	healthState, err := usableHealthState(observation, client.lastFailure)
	if err != nil {
		return ProbeResult{}, err
	}
	discovery, err := adapter.DiscoverModels(probeContext, client)
	if err != nil {
		return ProbeResult{}, mapProviderError(err)
	}
	if !discovery.Complete {
		return ProbeResult{}, newHealthError(CodeUpstreamInvalidResponse, provider.ReasonInvalidResponse)
	}

	// Automatic evidence is display-only for an explicit administrator choice.
	// Run it after mandatory work and suppress unrelated fingerprint failures.
	if configuredKind != provider.KindAuto && input.CollectManualEvidence {
		evidence, detectionErr := provider.AutoDetect(probeContext, client)
		if detectionErr == nil {
			if selected, selectErr := provider.SelectProvider(configuredKind, evidence); selectErr == nil {
				selection = selected
			}
		} else if parentErr := ctx.Err(); parentErr != nil {
			return ProbeResult{}, mapContextError(parentErr)
		}
	}

	finishedAt := prober.now()
	reasonCode, err := catalog.ParseHealthReasonCode(string(observation.Reason))
	if err != nil {
		return ProbeResult{}, newHealthError(CodeUpstreamInvalidResponse, provider.ReasonInvalidResponse)
	}
	providerEvidence, ok := catalogEvidence(selection.Evidence, finishedAt)
	if selection.Evidence.Matched && !ok {
		return ProbeResult{}, newHealthError(CodeUpstreamInvalidResponse, provider.ReasonInvalidResponse)
	}
	models := make([]catalog.DiscoveredModel, len(discovery.Models))
	for index, model := range discovery.Models {
		models[index] = catalog.DiscoveredModel{
			UpstreamModelID: model.ID,
			OwnedBy:         model.OwnedBy,
			MetadataJSON:    safeModelMetadata(selection.Effective, model),
		}
	}
	return ProbeResult{
		Selection: selection,
		Snapshot: catalog.VerifiedProbeSnapshot{
			ObservedAt:         finishedAt.UTC(),
			EffectiveProvider:  catalogProvider(selection.Effective),
			ProviderConfidence: catalogConfidence(confidence),
			HealthState:        healthState,
			LatencyMillis:      boundedLatencyMillis(startedAt, finishedAt),
			ReasonCode:         reasonCode,
			Models: catalog.ModelDiscoveryResult{
				Complete: true,
				Models:   models,
			},
			ProviderEvidence: providerEvidence,
		},
	}, nil
}

func selectAdapter(
	ctx context.Context,
	client provider.ProbeClient,
	configured provider.Kind,
) (provider.Selection, provider.Adapter, provider.Confidence, error) {
	if configured == provider.KindAuto {
		evidence, err := provider.AutoDetect(ctx, client)
		if err != nil {
			return provider.Selection{}, nil, "", err
		}
		selection, err := provider.SelectProvider(configured, evidence)
		if err != nil {
			return provider.Selection{}, nil, "", err
		}
		adapter, ok := provider.AdapterFor(selection.Effective)
		if !ok {
			return provider.Selection{}, nil, "", provider.NewProbeFailure(provider.CodeProbeFailed)
		}
		return selection, adapter, evidence.Confidence, nil
	}

	selection, err := provider.SelectProvider(configured, provider.Detection{})
	if err != nil {
		return provider.Selection{}, nil, "", err
	}
	adapter, ok := provider.AdapterFor(selection.Effective)
	if !ok {
		return provider.Selection{}, nil, "", provider.NewProbeFailure(provider.CodeProbeFailed)
	}
	return selection, adapter, provider.ConfidenceMedium, nil
}

func usableHealthState(observation provider.HealthObservation, lastFailure provider.ErrorCode) (catalog.HealthState, error) {
	switch observation.Signal {
	case provider.HealthSuccess:
		return catalog.HealthHealthy, nil
	case provider.HealthSoftOverload:
		return catalog.HealthDegraded, nil
	case provider.HealthHardFailure:
		return "", healthFailure(observation.Reason, lastFailure)
	default:
		return "", newHealthError(CodeUpstreamInvalidResponse, provider.ReasonInvalidResponse)
	}
}

func healthFailure(reason provider.HealthReason, lastFailure provider.ErrorCode) error {
	code := CodeUpstreamInvalidResponse
	switch lastFailure {
	case provider.CodeProbeTimeout:
		code = CodeUpstreamTimeout
	case provider.CodeProbeTLSFailed:
		code = CodeUpstreamTLSError
	case provider.CodeDestinationDenied:
		code = CodeDestinationNotAllowed
	case provider.CodeRedirectForbidden:
		code = CodeUpstreamRedirectForbidden
	case provider.CodeProbeFailed:
		code = CodeUpstreamUnreachable
	case provider.CodeResponseTooLarge:
		code = CodeUpstreamInvalidResponse
	default:
		switch reason {
		case provider.ReasonTimeout:
			code = CodeUpstreamTimeout
		case provider.ReasonTransportFailure:
			code = CodeUpstreamUnreachable
		}
	}
	return newHealthError(code, reason)
}

func mapProviderError(err error) error {
	code, ok := provider.CodeOf(err)
	if !ok {
		return newError(CodeUpstreamUnreachable)
	}
	switch code {
	case provider.CodeInvalidProvider:
		return newError(CodeValidationFailed)
	case provider.CodeDetectionInconclusive:
		return newError(CodeProviderDetectionInconclusive)
	case provider.CodeProbeTimeout:
		return newError(CodeUpstreamTimeout)
	case provider.CodeProbeCanceled:
		return newError(CodeProbeCanceled)
	case provider.CodeProbeTLSFailed:
		return newError(CodeUpstreamTLSError)
	case provider.CodeDestinationDenied:
		return newError(CodeDestinationNotAllowed)
	case provider.CodeRedirectForbidden:
		return newError(CodeUpstreamRedirectForbidden)
	case provider.CodeResponseTooLarge, provider.CodeInvalidResponse,
		provider.CodeAuthenticationFailed, provider.CodeOverloaded,
		provider.CodeUnexpectedStatus:
		return newError(CodeUpstreamInvalidResponse)
	default:
		return newError(CodeUpstreamUnreachable)
	}
}

func mapContextError(err error) error {
	switch err {
	case context.Canceled:
		return newError(CodeProbeCanceled)
	case context.DeadlineExceeded:
		return newError(CodeUpstreamTimeout)
	default:
		return newError(CodeUpstreamUnreachable)
	}
}

func mapUpstreamError(err error) error {
	code, ok := upstreamhttp.CodeOf(err)
	if !ok {
		return newError(CodeUpstreamUnreachable)
	}
	switch code {
	case upstreamhttp.CodeInvalidBaseURL:
		return newError(CodeInvalidBackendURL)
	case upstreamhttp.CodeInvalidOptions, upstreamhttp.CodeInvalidRequest:
		return newError(CodeValidationFailed)
	case upstreamhttp.CodeDestinationDenied:
		return newError(CodeDestinationNotAllowed)
	case upstreamhttp.CodeTLSFailed:
		return newError(CodeUpstreamTLSError)
	case upstreamhttp.CodeTimeout:
		return newError(CodeUpstreamTimeout)
	case upstreamhttp.CodeCanceled:
		return newError(CodeProbeCanceled)
	case upstreamhttp.CodeRedirectForbidden:
		return newError(CodeUpstreamRedirectForbidden)
	case upstreamhttp.CodeResponseTooLarge:
		return newError(CodeUpstreamInvalidResponse)
	default:
		return newError(CodeUpstreamUnreachable)
	}
}

func providerKind(value catalog.Provider) (provider.Kind, bool) {
	kind := provider.Kind(value)
	switch kind {
	case provider.KindAuto, provider.KindVLLM, provider.KindLlamaCPP, provider.KindSGLang, provider.KindLMStudio, provider.KindOllama, provider.KindGenericOpenAI:
		return kind, true
	default:
		return "", false
	}
}

func catalogProvider(value provider.Kind) catalog.Provider {
	return catalog.Provider(value)
}

func catalogConfidence(value provider.Confidence) catalog.ProviderConfidence {
	return catalog.ProviderConfidence(value)
}

func catalogEvidence(detection provider.Detection, observedAt time.Time) ([]catalog.ProviderEvidence, bool) {
	if !detection.Matched {
		return nil, true
	}
	var source catalog.ProviderEvidenceSource
	switch detection.Source {
	case provider.EvidenceModelInfoEndpoint:
		source = catalog.EvidenceSourceModelInfo
	case provider.EvidenceVersionEndpoint:
		source = catalog.EvidenceSourceVersion
	case provider.EvidencePropsEndpoint:
		source = catalog.EvidenceSourceProps
	case provider.EvidenceModelsEndpoint:
		source = catalog.EvidenceSourceModels
	default:
		return nil, false
	}
	var code catalog.ProviderEvidenceCode
	switch detection.Code {
	case provider.EvidenceSGLangModelInfoJSON:
		code = catalog.EvidenceCodeSGLangModelInfo
	case provider.EvidenceVLLMVersionJSON:
		code = catalog.EvidenceCodeVLLMVersion
	case provider.EvidenceLlamaPropsJSON:
		code = catalog.EvidenceCodeLlamaCPPProps
	case provider.EvidenceOpenAIModels:
		code = catalog.EvidenceCodeGenericModels
	default:
		return nil, false
	}
	return []catalog.ProviderEvidence{{
		Provider:   catalogProvider(detection.Provider),
		Source:     source,
		Code:       code,
		Confidence: catalogConfidence(detection.Confidence),
		ObservedAt: observedAt.UTC(),
		ExpiresAt:  nil,
		Summary:    detection.Summary,
	}}, true
}

func validBorrowedBearer(token []byte) bool {
	if len(token) > maxBearerTokenBytes {
		return false
	}
	for _, value := range token {
		if value <= 0x20 || value == 0x7f {
			return false
		}
	}
	return true
}

func boundedLatencyMillis(start, finish time.Time) int64 {
	duration := finish.Sub(start)
	if duration <= 0 {
		return 0
	}
	if duration > MaxCompositeProbeDuration {
		duration = MaxCompositeProbeDuration
	}
	return duration.Milliseconds()
}

func boundedCompositeDuration(configured time.Duration) time.Duration {
	if configured <= 0 || configured > MaxCompositeProbeDuration {
		return MaxCompositeProbeDuration
	}
	return configured
}

type fixedProbeClient struct {
	client      *upstreamhttp.Client
	bearer      []byte
	cache       map[string]provider.HTTPResponse
	lastFailure provider.ErrorCode
}

func newFixedProbeClient(client *upstreamhttp.Client, bearer []byte) *fixedProbeClient {
	return &fixedProbeClient{
		client: client,
		bearer: bearer,
		cache:  make(map[string]provider.HTTPResponse, 4),
	}
}

func (client *fixedProbeClient) Get(
	ctx context.Context,
	path string,
	maxBodyBytes int64,
) (provider.HTTPResponse, error) {
	if client == nil {
		return provider.HTTPResponse{}, provider.NewProbeFailure(provider.CodeProbeFailed)
	}
	client.lastFailure = ""
	if client.client == nil || !allowedProbeRequest(path, maxBodyBytes) {
		client.lastFailure = provider.CodeProbeFailed
		return provider.HTTPResponse{}, provider.NewProbeFailure(provider.CodeProbeFailed)
	}
	cacheKey := path
	if cached, ok := client.cache[cacheKey]; ok {
		return cloneProviderResponse(cached), nil
	}
	response, err := client.client.Get(ctx, upstreamhttp.Request{
		Path:         path,
		BearerToken:  client.bearer,
		MaxBodyBytes: maxBodyBytes,
	})
	if err != nil {
		mapped := mapUpstreamProbeFailure(err)
		if code, ok := provider.CodeOf(mapped); ok {
			client.lastFailure = code
		}
		return provider.HTTPResponse{}, mapped
	}
	result := provider.HTTPResponse{StatusCode: response.StatusCode, Body: append([]byte(nil), response.Body...)}
	client.cache[cacheKey] = result
	return cloneProviderResponse(result), nil
}

func (client *fixedProbeClient) close() {
	if client == nil {
		return
	}
	client.bearer = nil
	for path, response := range client.cache {
		clear(response.Body)
		delete(client.cache, path)
	}
	client.lastFailure = ""
}

func cloneProviderResponse(response provider.HTTPResponse) provider.HTTPResponse {
	return provider.HTTPResponse{
		StatusCode: response.StatusCode,
		Body:       append([]byte(nil), response.Body...),
	}
}

func allowedProbeRequest(path string, bodyLimit int64) bool {
	switch path {
	case "/version", "/props", "/health", "/model_info", "/get_model_info", "/ready":
		return bodyLimit > 0 && bodyLimit <= provider.MaxFingerprintBodyBytes
	case "/v1/models", "/metrics", "/v1/loads", "/server_info", "/get_server_info", "/api/v1/models", "/api/ps":
		return bodyLimit > 0 && bodyLimit <= provider.MaxModelsBodyBytes
	default:
		return false
	}
}

func mapUpstreamProbeFailure(err error) error {
	code, ok := upstreamhttp.CodeOf(err)
	if !ok {
		return provider.NewProbeFailure(provider.CodeProbeFailed)
	}
	switch code {
	case upstreamhttp.CodeTimeout:
		return provider.NewProbeFailure(provider.CodeProbeTimeout)
	case upstreamhttp.CodeCanceled:
		return provider.NewProbeFailure(provider.CodeProbeCanceled)
	case upstreamhttp.CodeTLSFailed:
		return provider.NewProbeFailure(provider.CodeProbeTLSFailed)
	case upstreamhttp.CodeDestinationDenied:
		return provider.NewProbeFailure(provider.CodeDestinationDenied)
	case upstreamhttp.CodeRedirectForbidden:
		return provider.NewProbeFailure(provider.CodeRedirectForbidden)
	case upstreamhttp.CodeResponseTooLarge:
		return provider.NewProbeFailure(provider.CodeResponseTooLarge)
	default:
		return provider.NewProbeFailure(provider.CodeProbeFailed)
	}
}
