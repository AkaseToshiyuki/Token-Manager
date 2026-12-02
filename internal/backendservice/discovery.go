package backendservice

import (
	"context"
	"net/netip"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type DiscoveryInput struct {
	BaseURL           string
	EffectiveProvider catalog.Provider
	BearerToken       []byte
}

type DiscoveryResult struct {
	BackendID       string
	BackendRevision int64
	ObservedAt      time.Time
	Models          catalog.ModelDiscoveryResult
}

func (prober *Prober) DiscoverModelsWithPermit(
	ctx context.Context,
	permit *ProbePermit,
	backendID string,
	input DiscoveryInput,
) (DiscoveryResult, error) {
	if prober == nil || prober.now == nil || prober.coordinator == nil || ctx == nil {
		return DiscoveryResult{}, newError(CodeValidationFailed)
	}
	kind, ok := providerKind(input.EffectiveProvider)
	if !ok || kind == provider.KindAuto || !validBorrowedBearer(input.BearerToken) {
		return DiscoveryResult{}, newError(CodeValidationFailed)
	}
	canonical, err := upstreamhttp.CanonicalizeBaseURL(input.BaseURL)
	if err != nil || canonical != input.BaseURL {
		return DiscoveryResult{}, newError(CodeInvalidBackendURL)
	}
	if !permit.claimFor(prober.coordinator, backendID) {
		return DiscoveryResult{}, newError(CodeValidationFailed)
	}
	probeContext, cancel := context.WithTimeout(ctx, boundedCompositeDuration(prober.duration))
	defer cancel()
	if err := probeContext.Err(); err != nil {
		return DiscoveryResult{}, mapContextError(err)
	}
	httpClient, err := upstreamhttp.New(probeContext, canonical, upstreamhttp.Options{
		AdditionalAllowedCIDRs: append([]netip.Prefix(nil), prober.additional...),
		Resolver:               prober.resolver,
		DialContext:            prober.dial,
	})
	if err != nil {
		return DiscoveryResult{}, mapUpstreamError(err)
	}
	defer httpClient.CloseIdleConnections()
	client := newFixedProbeClient(httpClient, input.BearerToken)
	defer client.close()
	adapter, ok := provider.AdapterFor(kind)
	if !ok {
		return DiscoveryResult{}, newError(CodeValidationFailed)
	}
	discovery, err := adapter.DiscoverModels(probeContext, client)
	if err != nil {
		return DiscoveryResult{}, mapProviderError(err)
	}
	if !discovery.Complete {
		return DiscoveryResult{}, newError(CodeUpstreamInvalidResponse)
	}
	models := make([]catalog.DiscoveredModel, len(discovery.Models))
	for index, model := range discovery.Models {
		models[index] = catalog.DiscoveredModel{
			UpstreamModelID: model.ID, OwnedBy: model.OwnedBy,
			MetadataJSON: safeModelMetadata(kind, model),
		}
	}
	return DiscoveryResult{
		BackendID: backendID, ObservedAt: prober.now().UTC().Truncate(time.Millisecond),
		Models: catalog.ModelDiscoveryResult{Complete: true, Models: models},
	}, nil
}

type ActiveDiscoveryService struct {
	repository *catalog.Repository
	prober     *Prober
}

func NewActiveDiscoveryService(repository *catalog.Repository, prober *Prober) (*ActiveDiscoveryService, error) {
	if repository == nil || prober == nil || prober.coordinator == nil || prober.now == nil {
		return nil, newError(CodeValidationFailed)
	}
	return &ActiveDiscoveryService{repository: repository, prober: prober}, nil
}

func (service *ActiveDiscoveryService) DiscoverBackendRevision(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
) (DiscoveryResult, error) {
	if service == nil || service.repository == nil || service.prober == nil || ctx == nil || expectedRevision < 1 {
		return DiscoveryResult{}, newError(CodeValidationFailed)
	}
	backend, err := service.repository.Get(ctx, backendID)
	if err != nil {
		return DiscoveryResult{}, err
	}
	if backend.Revision != expectedRevision {
		return DiscoveryResult{}, catalog.ErrStaleProbeResult
	}
	permit, err := service.prober.coordinator.TryAcquireBackend(backend.ID)
	if err != nil {
		return DiscoveryResult{}, err
	}
	defer permit.Release()
	health, err := service.repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		return DiscoveryResult{}, err
	}
	if health.BackendRevision != backend.Revision || health.Circuit != catalog.CircuitClosed ||
		(health.Health != catalog.HealthHealthy && health.Health != catalog.HealthDegraded) {
		return DiscoveryResult{}, catalog.ErrProbeNotPermitted
	}
	var result DiscoveryResult
	var probeErr error
	err = service.repository.WithEnabledCredentialAtRevision(
		ctx, backend.ID, backend.Revision,
		func(credentialType catalog.CredentialType, secret []byte) error {
			if credentialType != catalog.CredentialNone && credentialType != catalog.CredentialBearer {
				probeErr = newError(CodeValidationFailed)
				return nil
			}
			result, probeErr = service.prober.DiscoverModelsWithPermit(ctx, permit, backend.ID, DiscoveryInput{
				BaseURL: backend.BaseURL, EffectiveProvider: backend.EffectiveProvider, BearerToken: secret,
			})
			return nil
		},
	)
	if err != nil {
		return DiscoveryResult{}, err
	}
	if probeErr != nil {
		return DiscoveryResult{}, probeErr
	}
	if ctx.Err() != nil {
		return DiscoveryResult{}, mapContextError(ctx.Err())
	}
	if err := service.repository.ReconcileModels(
		ctx, backend.ID, backend.Revision, result.ObservedAt, result.Models,
	); err != nil {
		return DiscoveryResult{}, err
	}
	result.BackendRevision = backend.Revision
	return result, nil
}
