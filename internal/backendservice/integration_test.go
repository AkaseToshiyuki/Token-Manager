package backendservice_test

import (
	"bytes"
	"context"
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
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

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
		case "/version":
			_, _ = response.Write([]byte(`{"version":"0.27.1"}`))
		case "/health":
			response.WriteHeader(http.StatusNoContent)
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
		backend.EffectiveProvider != catalog.ProviderVLLM || !backend.Credential.Configured {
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
	if evidenceCount != 1 || requests.Load() != 3 {
		t.Fatalf("evidence/requests = %d/%d, want 1/3", evidenceCount, requests.Load())
	}
}
