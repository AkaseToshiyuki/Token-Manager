package backendservice

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/provider"
)

func TestDiscoverModelsWithPermitUsesBoundedModelAndCapacityEndpoints(t *testing.T) {
	prober, upstream, _ := newPipeProber(t, func(request *http.Request) fakeHTTPResponse {
		if request.URL.Path == "/metrics" {
			return fakeHTTPResponse{status: http.StatusOK, body: `vllm:cache_config_info{kv_cache_max_concurrency="12.41989"} 1`}
		}
		if request.URL.Path != "/v1/models" {
			t.Fatalf("discovery requested %q", request.URL.Path)
		}
		return fakeHTTPResponse{status: http.StatusOK, body: `{"data":[{"id":"model-a","owned_by":"team"}]}`}
	})
	observed := time.Unix(500, 987654321)
	prober.now = func() time.Time { return observed }
	permit, err := prober.coordinator.TryAcquireBackend("discovery-backend")
	if err != nil {
		t.Fatal(err)
	}
	defer permit.Release()
	result, err := prober.DiscoverModelsWithPermit(context.Background(), permit, "discovery-backend", DiscoveryInput{
		BaseURL: testBaseURL, EffectiveProvider: catalog.ProviderVLLM, BearerToken: []byte("discovery-secret"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.BackendID != "discovery-backend" || result.ObservedAt != observed.UTC().Truncate(time.Millisecond) ||
		!result.Models.Complete || len(result.Models.Models) != 1 ||
		result.Models.Models[0].UpstreamModelID != "model-a" || result.Models.Models[0].OwnedBy != "team" ||
		result.Models.Models[0].MetadataJSON != safeModelMetadata(provider.KindVLLM, provider.Model{ID: "model-a", OwnedBy: "team", ReportedConcurrency: 12}) {
		t.Fatalf("discovery result = %+v", result)
	}
	requests, _ := upstream.snapshot()
	if len(requests) != 2 || requests[1].path != "/metrics" || requests[1].authorization != "Bearer discovery-secret" || requests[0].authorization != "Bearer discovery-secret" {
		t.Fatalf("discovery requests = %+v", requests)
	}
}

func TestDiscoverModelsWithPermitRejectsIncompleteResponse(t *testing.T) {
	prober, _, _ := newPipeProber(t, func(*http.Request) fakeHTTPResponse {
		return fakeHTTPResponse{status: http.StatusOK, body: `{"data":[{"id":"duplicate"},{"id":"duplicate"}]}`}
	})
	permit, err := prober.coordinator.TryAcquireBackend("invalid-discovery")
	if err != nil {
		t.Fatal(err)
	}
	defer permit.Release()
	if _, err := prober.DiscoverModelsWithPermit(context.Background(), permit, "invalid-discovery", DiscoveryInput{
		BaseURL: testBaseURL, EffectiveProvider: catalog.ProviderVLLM,
	}); code(t, err) != CodeUpstreamInvalidResponse {
		t.Fatalf("invalid discovery error = %v", err)
	}
}
