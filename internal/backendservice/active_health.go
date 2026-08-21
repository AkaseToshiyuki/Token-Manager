package backendservice

import (
	"context"
	"strings"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

type ActiveHealthOptions struct {
	Policy healthstate.Policy
}

// ActiveHealthService owns the required permit -> Begin -> credential borrow
// -> network -> Complete ordering for one enabled Backend health check.
type ActiveHealthService struct {
	repository *catalog.Repository
	prober     *Prober
	policy     healthstate.Policy
}

func NewActiveHealthService(
	repository *catalog.Repository,
	prober *Prober,
	options ActiveHealthOptions,
) (*ActiveHealthService, error) {
	if repository == nil || prober == nil || prober.coordinator == nil || prober.now == nil {
		return nil, newError(CodeValidationFailed)
	}
	policy := options.Policy
	if policy == (healthstate.Policy{}) {
		policy = healthstate.DefaultPolicy()
	}
	if _, err := healthstate.BeginProbe(policy, healthstate.Initial(), prober.now()); err != nil {
		return nil, newError(CodeValidationFailed)
	}
	return &ActiveHealthService{repository: repository, prober: prober, policy: policy}, nil
}

func (service *ActiveHealthService) CheckBackend(ctx context.Context, backendID string) (catalog.BackendHealth, error) {
	return service.CheckBackendRevision(ctx, backendID, 0)
}

func (service *ActiveHealthService) CheckBackendRevision(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
) (catalog.BackendHealth, error) {
	if service == nil || service.repository == nil || service.prober == nil || ctx == nil ||
		strings.TrimSpace(backendID) == "" || expectedRevision < 0 {
		return catalog.BackendHealth{}, newError(CodeValidationFailed)
	}
	backend, err := service.repository.Get(ctx, backendID)
	if err != nil {
		return catalog.BackendHealth{}, err
	}
	if expectedRevision > 0 && backend.Revision != expectedRevision {
		return catalog.BackendHealth{}, catalog.ErrStaleProbeResult
	}
	permit, err := service.prober.coordinator.TryAcquireBackend(backend.ID)
	if err != nil {
		return catalog.BackendHealth{}, err
	}
	defer permit.Release()
	attempt, err := service.repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, service.policy)
	if err != nil {
		return catalog.BackendHealth{}, err
	}

	var observation catalog.HealthProbeObservation
	var probeErr error
	err = service.repository.WithEnabledCredentialAtRevision(
		ctx, backend.ID, attempt.BackendRevision(),
		func(credentialType catalog.CredentialType, secret []byte) error {
			if credentialType != catalog.CredentialNone && credentialType != catalog.CredentialBearer {
				probeErr = newError(CodeValidationFailed)
				return nil
			}
			observation, probeErr = service.prober.CheckHealthWithPermit(ctx, permit, backend.ID, HealthCheckInput{
				BaseURL: backend.BaseURL, EffectiveProvider: backend.EffectiveProvider, BearerToken: secret,
			})
			return nil
		},
	)
	if err != nil {
		return catalog.BackendHealth{}, err
	}
	if probeErr != nil {
		return catalog.BackendHealth{}, probeErr
	}
	if ctx.Err() != nil {
		return catalog.BackendHealth{}, mapContextError(ctx.Err())
	}
	completed, err := service.repository.CompleteHealthProbe(ctx, attempt, observation)
	if err != nil {
		return catalog.BackendHealth{}, err
	}
	return completed, nil
}
