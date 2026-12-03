package backendservice_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestActiveDiscoveryReconcilesCompleteSnapshotsAndHonorsCircuit(t *testing.T) {
	const bearer = "active-discovery-bearer"
	var modelDocument atomic.Value
	modelDocument.Store(`{"data":[{"id":"model-a"}]}`)
	var modelRequests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+bearer {
			response.WriteHeader(http.StatusUnauthorized)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/version":
			_, _ = response.Write([]byte(`{"version":"0.27.1"}`))
		case "/health":
			response.WriteHeader(http.StatusNoContent)
		case "/v1/models":
			modelRequests.Add(1)
			_, _ = response.Write([]byte(modelDocument.Load().(string)))
		default:
			http.NotFound(response, request)
		}
	}))
	t.Cleanup(upstream.Close)
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "active-discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	repository, err := catalog.NewRepository(database.DB(), bytes.Repeat([]byte{0x4c}, 32))
	if err != nil {
		t.Fatal(err)
	}
	prober, err := backendservice.NewProber(backendservice.Options{})
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(bearer)
	verified, err := prober.Probe(ctx, backendservice.ProbeInput{
		BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto, BearerToken: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := repository.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
		Name: "active-discovery", BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto,
		Credential: catalog.BearerCredential(secret), Probe: verified.Snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := backendservice.NewActiveDiscoveryService(repository, prober)
	if err != nil {
		t.Fatal(err)
	}
	beforeHealth, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	modelDocument.Store(`{"data":[{"id":"model-b","owned_by":"new-owner"}]}`)
	result, err := service.DiscoverBackendRevision(ctx, backend.ID, backend.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if result.BackendRevision != backend.Revision || len(result.Models.Models) != 1 {
		t.Fatalf("active discovery result = %+v", result)
	}
	models, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].Availability != catalog.ModelUnavailable ||
		models[1].UpstreamModelID != "model-b" || models[1].Availability != catalog.ModelAvailable {
		t.Fatalf("reconciled models = %+v", models)
	}
	afterHealth, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterHealth.StateVersion != beforeHealth.StateVersion || afterHealth.LastDiscoveryAt == nil ||
		*afterHealth.LastDiscoveryAt != result.ObservedAt.UnixMilli() {
		t.Fatalf("discovery health metadata = before:%+v after:%+v", beforeHealth, afterHealth)
	}

	beforeInvalidModels := append([]catalog.PhysicalModel(nil), models...)
	beforeInvalidHealth := afterHealth
	modelDocument.Store(`{"data":[{"id":"duplicate"},{"id":"duplicate"}]}`)
	if _, err := service.DiscoverBackendRevision(ctx, backend.ID, backend.Revision); err == nil {
		t.Fatal("invalid discovery unexpectedly succeeded")
	}
	afterInvalidModels, err := repository.ListModels(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterInvalidHealth, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterInvalidModels, beforeInvalidModels) || !reflect.DeepEqual(afterInvalidHealth, beforeInvalidHealth) {
		t.Fatalf("invalid discovery changed durable state")
	}

	policy := healthstate.DefaultPolicy()
	for range policy.HardFailureThreshold {
		attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, policy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repository.CompleteHealthProbe(ctx, attempt, catalog.HealthProbeObservation{
			Signal: catalog.ProbeHardFailure, LatencyMillis: 1, ReasonCode: catalog.ReasonTransportFailure,
		}); err != nil {
			t.Fatal(err)
		}
	}
	requestsBeforeOpen := modelRequests.Load()
	if _, err := service.DiscoverBackendRevision(ctx, backend.ID, backend.Revision); !errors.Is(err, catalog.ErrProbeNotPermitted) {
		t.Fatalf("open-circuit discovery error = %v", err)
	}
	if modelRequests.Load() != requestsBeforeOpen {
		t.Fatal("open-circuit discovery sent a models request")
	}
}

func TestManagementServiceProbesOnlyRequiredMutationBoundaries(t *testing.T) {
	const acceptedBearer = "management-new-secret"
	var requests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.Header.Get("Authorization") != "Bearer "+acceptedBearer {
			response.WriteHeader(http.StatusUnauthorized)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/version":
			_, _ = response.Write([]byte(`{"version":"0.27.1"}`))
		case "/health":
			response.WriteHeader(http.StatusNoContent)
		case "/v1/models":
			_, _ = response.Write([]byte(`{"data":[{"id":"management-model"}]}`))
		default:
			http.NotFound(response, request)
		}
	}))
	t.Cleanup(upstream.Close)
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "management.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	repository, err := catalog.NewRepository(database.DB(), bytes.Repeat([]byte{0x2d}, 32))
	if err != nil {
		t.Fatal(err)
	}
	prober, err := backendservice.NewProber(backendservice.Options{})
	if err != nil {
		t.Fatal(err)
	}
	health, err := backendservice.NewActiveHealthService(repository, prober, backendservice.ActiveHealthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	discovery, err := backendservice.NewActiveDiscoveryService(repository, prober)
	if err != nil {
		t.Fatal(err)
	}
	management, err := backendservice.NewManagementService(repository, prober, health, discovery)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := management.TestConnection(ctx, backendservice.ConnectionInput{
		BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto,
		Credential: catalog.BearerCredential([]byte(acceptedBearer)),
	}); err != nil {
		t.Fatal(err)
	}
	if listed, err := management.ListBackends(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("connection test persisted Backends: %+v / %v", listed, err)
	}
	afterTestRequests := requests.Load()
	if afterTestRequests != 6 {
		t.Fatalf("connection test requests = %d, want 6", afterTestRequests)
	}

	draft, err := management.CreateBackend(ctx, backendservice.CreateBackendInput{
		Name: "management-draft", BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto,
		Credential: catalog.BearerCredential([]byte("management-old-secret")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if draft.Enabled || requests.Load() != afterTestRequests {
		t.Fatalf("disabled create performed network work: %+v / %d", draft, requests.Load())
	}
	replaced, err := management.UpdateBackend(ctx, draft.ID, draft.Revision, backendservice.UpdateBackendInput{
		Name: draft.Name, BaseURL: draft.BaseURL, ConfiguredProvider: draft.ConfiguredProvider,
		Credential: catalog.ReplaceCredential([]byte(acceptedBearer)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Enabled || replaced.EffectiveProvider != "" || requests.Load() != afterTestRequests {
		t.Fatalf("disabled credential update = %+v / requests %d", replaced, requests.Load())
	}
	enabled, err := management.UpdateBackend(ctx, replaced.ID, replaced.Revision, backendservice.UpdateBackendInput{
		Name: replaced.Name, BaseURL: replaced.BaseURL, ConfiguredProvider: replaced.ConfiguredProvider,
		Enabled: true, Credential: catalog.PreserveCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !enabled.Enabled || enabled.EffectiveProvider != catalog.ProviderVLLM || requests.Load() != afterTestRequests+6 {
		t.Fatalf("verified enable = %+v / requests %d", enabled, requests.Load())
	}
	beforeRenameRequests := requests.Load()
	renamed, err := management.UpdateBackend(ctx, enabled.ID, enabled.Revision, backendservice.UpdateBackendInput{
		Name: "management-renamed", BaseURL: enabled.BaseURL, ConfiguredProvider: enabled.ConfiguredProvider,
		Enabled: true, Credential: catalog.PreserveCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.Name != "management-renamed" || requests.Load() != beforeRenameRequests {
		t.Fatalf("name carry performed probe: %+v / %d", renamed, requests.Load())
	}
	providerChanged, err := management.UpdateBackend(ctx, renamed.ID, renamed.Revision, backendservice.UpdateBackendInput{
		Name: renamed.Name, BaseURL: renamed.BaseURL, ConfiguredProvider: catalog.ProviderVLLM,
		Enabled: true, Credential: catalog.PreserveCredential(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if providerChanged.ConfiguredProvider != catalog.ProviderVLLM || requests.Load() != beforeRenameRequests+6 {
		t.Fatalf("provider verified update = %+v / requests %d", providerChanged, requests.Load())
	}
	beforeStaleRequests := requests.Load()
	if _, err := management.UpdateBackend(ctx, providerChanged.ID, providerChanged.Revision-1, backendservice.UpdateBackendInput{
		Name: "stale", BaseURL: providerChanged.BaseURL, ConfiguredProvider: providerChanged.ConfiguredProvider,
		Enabled: true, Credential: catalog.PreserveCredential(),
	}); !errors.Is(err, catalog.ErrRevisionConflict) {
		t.Fatalf("stale management update error = %v", err)
	}
	if requests.Load() != beforeStaleRequests {
		t.Fatal("stale management update performed network work")
	}
}

func TestActiveHealthServiceBorrowsCredentialAndSkipsCanceledWrites(t *testing.T) {
	const bearer = "active-health-bearer"
	var mode atomic.Int64
	var healthRequests atomic.Int64
	var modelRequests atomic.Int64
	started := make(chan struct{})
	var startedOnce sync.Once
	upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+bearer {
			response.WriteHeader(http.StatusUnauthorized)
			return
		}
		response.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/version":
			_, _ = response.Write([]byte(`{"version":"0.27.1"}`))
		case "/health":
			healthRequests.Add(1)
			switch mode.Load() {
			case 1:
				response.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				startedOnce.Do(func() { close(started) })
				<-request.Context().Done()
			default:
				response.WriteHeader(http.StatusNoContent)
			}
		case "/v1/models":
			modelRequests.Add(1)
			_, _ = response.Write([]byte(`{"data":[{"id":"active-model"}]}`))
		default:
			http.NotFound(response, request)
		}
	}))
	t.Cleanup(upstream.Close)

	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "active-health.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	repository, err := catalog.NewRepository(database.DB(), bytes.Repeat([]byte{0x6b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	prober, err := backendservice.NewProber(backendservice.Options{})
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte(bearer)
	verified, err := prober.Probe(ctx, backendservice.ProbeInput{
		BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto, BearerToken: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := repository.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
		Name: "active-health", BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto,
		Credential: catalog.BearerCredential(secret), Probe: verified.Snapshot,
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := backendservice.NewActiveHealthService(repository, prober, backendservice.ActiveHealthOptions{})
	if err != nil {
		t.Fatal(err)
	}
	beforeModels := modelRequests.Load()
	before, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	degraded, err := service.CheckBackend(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if degraded.Health != catalog.HealthDegraded || degraded.Circuit != catalog.CircuitClosed ||
		degraded.ConsecutiveFailures != 1 || degraded.LastReasonCode != catalog.ReasonUpstreamServerError ||
		degraded.StateVersion != before.StateVersion+1 {
		t.Fatalf("active health failure = %+v, before = %+v", degraded, before)
	}
	if modelRequests.Load() != beforeModels || healthRequests.Load() != 2 {
		t.Fatalf("active health requests health/models = %d/%d", healthRequests.Load(), modelRequests.Load())
	}

	mode.Store(2)
	beforeCancel, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	cancelContext, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := service.CheckBackend(cancelContext, backend.ID)
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelable active health request did not start")
	}
	cancel()
	select {
	case err := <-result:
		if code, ok := backendservice.CodeOf(err); !ok || code != backendservice.CodeProbeCanceled {
			t.Fatalf("canceled active health error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("active health cancellation did not return")
	}
	afterCancel, err := repository.GetBackendHealth(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterCancel, beforeCancel) {
		t.Fatalf("canceled active health changed state: before=%+v after=%+v", beforeCancel, afterCancel)
	}
}

func TestCompositeProbePersistsAsVerifiedCatalogSnapshot(t *testing.T) {
	for _, test := range []struct {
		kind                                                     catalog.Provider
		fingerprintPath, fingerprintBody, healthPath, healthBody string
		healthStatus                                             int
		requests                                                 int64
	}{
		{catalog.ProviderVLLM, "/version", `{"version":"0.27.1"}`, "/health", "", 204, 6},
		{catalog.ProviderLlamaCPP, "/props", `{"default_generation_settings":{"n_ctx":4096},"total_slots":2,"chat_template":"fixture"}`, "/health", `{"status":"ok"}`, 200, 6},
		{catalog.ProviderSGLang, "/model_info", `{"model_path":"fixture","tokenizer_path":"fixture","is_generation":true,"preferred_sampling_params":null}`, "/ready", "", 200, 6},
		{catalog.ProviderSGLang, "/get_model_info", `{"model_path":"fixture","tokenizer_path":"fixture","is_generation":true,"preferred_sampling_params":null}`, "/health", "", 200, 8},
	} {
		t.Run(string(test.kind)+test.fingerprintPath, func(t *testing.T) {
			const bearer = "integration-bearer"
			var requests atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				requests.Add(1)
				if request.Header.Get("Authorization") != "Bearer "+bearer {
					http.Error(response, "unauthorized", http.StatusUnauthorized)
					return
				}
				response.Header().Set("Content-Type", "application/json")
				switch request.URL.Path {
				case test.fingerprintPath:
					_, _ = response.Write([]byte(test.fingerprintBody))
				case test.healthPath:
					response.WriteHeader(test.healthStatus)
					_, _ = response.Write([]byte(test.healthBody))
				case "/v1/models":
					_, _ = response.Write([]byte(`{"object":"list","data":[{"id":"model-a","owned_by":"integration"}]}`))
				default:
					http.NotFound(response, request)
				}
			}))
			t.Cleanup(upstream.Close)

			ctx := context.Background()
			database, err := store.Open(ctx, filepath.Join(t.TempDir(), "tokenmanager.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			repository, err := catalog.NewRepository(database.DB(), bytes.Repeat([]byte{0x5a}, 32))
			if err != nil {
				t.Fatal(err)
			}
			prober, err := backendservice.NewProber(backendservice.Options{})
			if err != nil {
				t.Fatal(err)
			}
			secret := []byte(bearer)
			result, err := prober.Probe(ctx, backendservice.ProbeInput{
				BaseURL: upstream.URL, ConfiguredProvider: catalog.ProviderAuto, BearerToken: secret,
			})
			if err != nil {
				t.Fatal(err)
			}
			backend, err := repository.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
				Name: "integration-vllm", BaseURL: upstream.URL,
				ConfiguredProvider: catalog.ProviderAuto,
				Credential:         catalog.BearerCredential(secret),
				Probe:              result.Snapshot,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !backend.Enabled || backend.VerifiedRevision != backend.Revision ||
				backend.EffectiveProvider != test.kind || !backend.Credential.Configured {
				t.Fatalf("verified Backend = %+v", backend)
			}
			models, err := repository.ListModels(ctx, backend.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(models) != 1 || models[0].UpstreamModelID != "model-a" ||
				models[0].Availability != catalog.ModelAvailable {
				t.Fatalf("persisted models = %+v", models)
			}
			var evidenceCount int
			if err := database.DB().QueryRowContext(ctx, `
SELECT COUNT(*) FROM provider_evidence
WHERE backend_id = ? AND backend_revision = ?`, backend.ID, backend.Revision).Scan(&evidenceCount); err != nil {
				t.Fatal(err)
			}
			if evidenceCount != 1 || requests.Load() != test.requests {
				t.Fatalf("evidence/requests = %d/%d, want 1/%d", evidenceCount, requests.Load(), test.requests)
			}
		})
	}
}
