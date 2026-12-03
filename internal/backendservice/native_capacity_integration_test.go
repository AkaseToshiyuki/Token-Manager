package backendservice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestNativeModelDiscoveryFeedsAuthorizedRoute(t *testing.T) {
	for _, tc := range []struct {
		kind       catalog.Provider
		path, body string
		slots      int
		window     int64
	}{
		{catalog.ProviderLMStudio, "/api/v1/models", `{"models":[{"type":"llm","key":"m","loaded_instances":[{"id":"m","config":{"context_length":4096,"parallel":4}}]}]}`, 4, 4096},
		{catalog.ProviderOllama, "/api/ps", `{"models":[{"model":"m","name":"m","context_length":8192}]}`, 1, 8192},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			ctx := context.Background()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("invalid native probe")
					w.WriteHeader(403)
					return
				}
				switch r.URL.Path {
				case "/v1/models":
					_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
				case tc.path:
					_, _ = w.Write([]byte(tc.body))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			prober, err := backendservice.NewProber(backendservice.Options{})
			if err != nil {
				t.Fatal(err)
			}
			probe, err := prober.Probe(ctx, backendservice.ProbeInput{BaseURL: server.URL, ConfiguredProvider: tc.kind, BearerToken: []byte("fixture")})
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(ctx, filepath.Join(t.TempDir(), "native.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			repo, err := catalog.NewRepository(db.DB(), bytes.Repeat([]byte{1}, 32))
			if err != nil {
				t.Fatal(err)
			}
			b, err := repo.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{Name: "native", BaseURL: server.URL, ConfiguredProvider: tc.kind, Credential: catalog.BearerCredential([]byte("fixture")), Probe: probe.Snapshot})
			if err != nil {
				t.Fatal(err)
			}
			models, err := repo.ListModels(ctx, b.ID)
			if err != nil || len(models) != 1 {
				t.Fatal(models, err)
			}
			m, err := repo.CreateLogicalModel(ctx, catalog.CreateLogicalModelInput{Name: "route", Enabled: true, Targets: []catalog.RouteTargetInput{{PhysicalModelID: models[0].ID, Enabled: true}}})
			if err != nil {
				t.Fatal(err)
			}
			dispatch, err := repo.GetDispatchModel(ctx, m.Name, []string{m.ID})
			if err != nil || len(dispatch.Targets) != 1 || dispatch.Targets[0].MaxConcurrency != tc.slots {
				t.Fatal(dispatch, err)
			}
			public, err := repo.ListRoutableLogicalModels(ctx, []string{m.ID})
			if err != nil || len(public) != 1 || public[0].ContextLength != tc.window {
				t.Fatal(public, err)
			}
			if !json.Valid([]byte(models[0].MetadataJSON)) {
				t.Fatal("invalid metadata")
			}
		})
	}
}
