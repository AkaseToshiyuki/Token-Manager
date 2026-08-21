package backendservice_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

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
