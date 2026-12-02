package backendservice

import (
	"context"
	"fmt"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

type ManagementService struct {
	repository *catalog.Repository
	prober     *Prober
	health     *ActiveHealthService
	discovery  *ActiveDiscoveryService
}

type ConnectionInput struct {
	BaseURL               string
	ConfiguredProvider    catalog.Provider
	Credential            catalog.CredentialInput
	CollectManualEvidence bool
}

type CreateBackendInput struct {
	Name               string
	BaseURL            string
	ConfiguredProvider catalog.Provider
	Enabled            bool
	Credential         catalog.CredentialInput
}

// UpdateBackendInput is the complete desired mutable state assembled by the
// HTTP PATCH layer. Credential uses explicit preserve/replace/clear semantics.
type UpdateBackendInput struct {
	Name               string
	BaseURL            string
	ConfiguredProvider catalog.Provider
	Enabled            bool
	Credential         catalog.CredentialUpdate
}

func NewManagementService(
	repository *catalog.Repository,
	prober *Prober,
	health *ActiveHealthService,
	discovery *ActiveDiscoveryService,
) (*ManagementService, error) {
	if repository == nil || prober == nil || health == nil || discovery == nil {
		return nil, newError(CodeValidationFailed)
	}
	return &ManagementService{repository: repository, prober: prober, health: health, discovery: discovery}, nil
}

func (service *ManagementService) TestConnection(ctx context.Context, input ConnectionInput) (ProbeResult, error) {
	if service == nil || service.prober == nil || ctx == nil {
		return ProbeResult{}, newError(CodeValidationFailed)
	}
	if err := validateCanonicalManagementURL(input.BaseURL); err != nil {
		return ProbeResult{}, err
	}
	token, err := borrowedCredentialToken(input.Credential)
	if err != nil {
		return ProbeResult{}, err
	}
	return service.prober.Probe(ctx, ProbeInput{
		BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
		BearerToken: token, CollectManualEvidence: input.CollectManualEvidence,
	})
}

func (service *ManagementService) CreateBackend(
	ctx context.Context,
	input CreateBackendInput,
) (catalog.Backend, error) {
	if service == nil || service.repository == nil || ctx == nil {
		return catalog.Backend{}, newError(CodeValidationFailed)
	}
	if err := validateCanonicalManagementURL(input.BaseURL); err != nil {
		return catalog.Backend{}, err
	}
	if !input.Enabled {
		return service.repository.Create(ctx, catalog.CreateBackendInput{
			Name: input.Name, BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
			Enabled: false, Credential: input.Credential,
		})
	}
	probe, err := service.TestConnection(ctx, ConnectionInput{
		BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
		Credential: input.Credential, CollectManualEvidence: true,
	})
	if err != nil {
		return catalog.Backend{}, err
	}
	return service.repository.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
		Name: input.Name, BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
		Credential: input.Credential, Probe: probe.Snapshot,
	})
}

func (service *ManagementService) UpdateBackend(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	input UpdateBackendInput,
) (catalog.Backend, error) {
	if service == nil || service.repository == nil || ctx == nil || expectedRevision < 1 {
		return catalog.Backend{}, newError(CodeValidationFailed)
	}
	if err := validateCanonicalManagementURL(input.BaseURL); err != nil {
		return catalog.Backend{}, err
	}
	current, err := service.repository.Get(ctx, backendID)
	if err != nil {
		return catalog.Backend{}, err
	}
	if current.Revision != expectedRevision {
		return catalog.Backend{}, catalog.ErrRevisionConflict
	}
	mode, replacement, err := normalizeCredentialUpdate(input.Credential)
	if err != nil {
		return catalog.Backend{}, err
	}
	if err := current.CheckCredentialDestination(input.BaseURL, mode); err != nil {
		return catalog.Backend{}, err
	}
	credentialChanged := mode == catalog.CredentialReplace ||
		(mode == catalog.CredentialClear && current.Credential.Configured)
	connectionChanged := current.BaseURL != input.BaseURL ||
		current.ConfiguredProvider != input.ConfiguredProvider || credentialChanged

	if !input.Enabled {
		effective := current.EffectiveProvider
		confidence := current.ProviderConfidence
		if connectionChanged {
			effective = ""
			confidence = ""
		}
		return service.repository.UpdateToDisabled(ctx, backendID, expectedRevision, catalog.UpdateBackendInput{
			Name: input.Name, BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
			EffectiveProvider: effective, ProviderConfidence: confidence,
		}, input.Credential)
	}

	if current.Enabled && !connectionChanged {
		return service.repository.Update(ctx, backendID, expectedRevision, catalog.UpdateBackendInput{
			Name: input.Name, BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
			EffectiveProvider: current.EffectiveProvider, ProviderConfidence: current.ProviderConfidence,
		})
	}

	probeInput := ProbeInput{
		BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider, CollectManualEvidence: true,
	}
	var probe ProbeResult
	var probeErr error
	switch mode {
	case catalog.CredentialPreserve:
		err = service.repository.WithCredentialAtRevision(ctx, backendID, expectedRevision, func(_ catalog.CredentialType, secret []byte) error {
			probeInput.BearerToken = secret
			probe, probeErr = service.prober.Probe(ctx, probeInput)
			probeInput.BearerToken = nil
			return nil
		})
		if err != nil {
			return catalog.Backend{}, err
		}
		if probeErr != nil {
			return catalog.Backend{}, probeErr
		}
	case catalog.CredentialReplace:
		probeInput.BearerToken = replacement
		probe, err = service.prober.Probe(ctx, probeInput)
		probeInput.BearerToken = nil
		if err != nil {
			return catalog.Backend{}, err
		}
	case catalog.CredentialClear:
		probe, err = service.prober.Probe(ctx, probeInput)
		if err != nil {
			return catalog.Backend{}, err
		}
	}
	return service.repository.UpdateFromVerifiedProbe(ctx, backendID, expectedRevision, catalog.UpdateVerifiedBackendInput{
		Name: input.Name, BaseURL: input.BaseURL, ConfiguredProvider: input.ConfiguredProvider,
		Credential: input.Credential, Probe: probe.Snapshot,
	})
}

func (service *ManagementService) ListBackends(ctx context.Context) ([]catalog.Backend, error) {
	return service.repository.List(ctx)
}

func (service *ManagementService) GetBackend(ctx context.Context, backendID string) (catalog.Backend, error) {
	return service.repository.Get(ctx, backendID)
}

func (service *ManagementService) GetBackendHealth(ctx context.Context, backendID string) (catalog.BackendHealth, error) {
	return service.repository.GetBackendHealth(ctx, backendID)
}

func (service *ManagementService) ListModels(ctx context.Context, backendID string) ([]catalog.PhysicalModel, error) {
	return service.repository.ListModels(ctx, backendID)
}

func (service *ManagementService) ListModelsPage(
	ctx context.Context,
	backendID string,
	limit int,
	after *catalog.ModelCursor,
) (catalog.ModelPage, error) {
	return service.repository.ListModelsPage(ctx, backendID, limit, after)
}

func (service *ManagementService) GetModelSummary(ctx context.Context, backendID string) (catalog.ModelSummary, error) {
	return service.repository.GetModelSummary(ctx, backendID)
}

func (service *ManagementService) ListHealthEvents(
	ctx context.Context,
	backendID string,
	limit int,
	beforeID int64,
) (catalog.HealthEventPage, error) {
	return service.repository.ListHealthEvents(ctx, backendID, limit, beforeID)
}

func (service *ManagementService) ArchiveBackend(ctx context.Context, backendID string, revision int64) error {
	return service.repository.Archive(ctx, backendID, revision)
}

func (service *ManagementService) ProbeBackend(
	ctx context.Context,
	backendID string,
	revision int64,
) (catalog.BackendHealth, error) {
	health, err := service.health.CheckBackendRevision(ctx, backendID, revision)
	if err != nil {
		return catalog.BackendHealth{}, err
	}
	if health.LastReasonCode != catalog.ReasonProbeOK && health.LastReasonCode != catalog.ReasonOverloaded {
		return health, healthErrorForReason(health.LastReasonCode)
	}
	if _, err := service.discovery.DiscoverBackendRevision(ctx, backendID, revision); err != nil {
		return health, err
	}
	return service.repository.GetBackendHealth(ctx, backendID)
}

func validateCanonicalManagementURL(value string) error {
	canonical, err := upstreamhttp.CanonicalizeBaseURL(value)
	if err != nil || canonical != value {
		return newError(CodeInvalidBackendURL)
	}
	return nil
}

func borrowedCredentialToken(input catalog.CredentialInput) ([]byte, error) {
	switch input.Type {
	case "", catalog.CredentialNone:
		if len(input.Secret) != 0 {
			return nil, newError(CodeValidationFailed)
		}
		return nil, nil
	case catalog.CredentialBearer:
		if !validBorrowedBearer(input.Secret) {
			return nil, newError(CodeValidationFailed)
		}
		return input.Secret, nil
	default:
		return nil, newError(CodeValidationFailed)
	}
}

func normalizeCredentialUpdate(input catalog.CredentialUpdate) (catalog.CredentialUpdateMode, []byte, error) {
	mode := input.Mode
	if mode == "" {
		mode = catalog.CredentialPreserve
	}
	switch mode {
	case catalog.CredentialPreserve, catalog.CredentialClear:
		if len(input.Secret) != 0 {
			return "", nil, newError(CodeValidationFailed)
		}
		return mode, nil, nil
	case catalog.CredentialReplace:
		if !validBorrowedBearer(input.Secret) {
			return "", nil, newError(CodeValidationFailed)
		}
		return mode, input.Secret, nil
	default:
		return "", nil, newError(CodeValidationFailed)
	}
}

func healthErrorForReason(reason catalog.HealthReasonCode) error {
	code := CodeUpstreamInvalidResponse
	switch reason {
	case catalog.ReasonTimeout:
		code = CodeUpstreamTimeout
	case catalog.ReasonTransportFailure:
		code = CodeUpstreamUnreachable
	case catalog.ReasonAuthenticationFailed, catalog.ReasonLoading,
		catalog.ReasonUpstreamServerError, catalog.ReasonUnexpectedStatus, catalog.ReasonInvalidResponse:
	default:
		return fmt.Errorf("%w: unsupported persisted health reason", catalog.ErrInvalidInput)
	}
	return &Error{code: code, reason: reason}
}
