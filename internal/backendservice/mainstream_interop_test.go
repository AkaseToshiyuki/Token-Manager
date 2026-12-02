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
	"github.com/AkaseToshiyuki/TokenManager/internal/upstreamhttp"
)

// Real HTTP, SQLite and route authorization against synthetic OpenAI catalogs.
// No model, generator, engine-native API or downloaded credential is used.
func TestMainstreamOpenAICatalogsRemainRoutableWithoutRuntimeContext(t *testing.T) {
	for _, tc := range []struct {
		name, id, listing string
		mode              catalog.Provider
	}{
		{"ollama-minimal", "coder:latest", `{"data":[{"id":"coder:latest"}]}`, catalog.ProviderGenericOpenAI},
		{"ollama-openai", "library/coder:7b", `{"object":"list","data":[{"id":"library/coder:7b","object":"model","created":1700000000,"owned_by":"library"}]}`, catalog.ProviderAuto},
		{"lm-studio-minimal", "community/coder-instruct", `{"data":[{"id":"community/coder-instruct"}]}`, catalog.ProviderGenericOpenAI},
		{"lm-studio-card-not-instance", "community/coder", `{"data":[{"id":"community/coder","max_context_length":131072,"context_length":65536,"owned_by":"organization_owner"}]}`, catalog.ProviderGenericOpenAI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
					t.Error("unexpected request method, credentials or query")
					w.WriteHeader(400)
					return
				}
				switch r.URL.Path {
				case "/v1/models":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(tc.listing))
				case "/model_info", "/get_model_info", "/version", "/props":
					if tc.mode != catalog.ProviderAuto {
						t.Error("explicit generic mode must not require native endpoints")
					}
					http.NotFound(w, r)
				default:
					t.Errorf("unexpected path: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(up.Close)
			p, err := backendservice.NewProber(backendservice.Options{})
			if err != nil {
				t.Fatal(err)
			}
			origin, err := upstreamhttp.NormalizeServerBaseURL(up.URL + "/v1")
			if err != nil || origin != up.URL {
				t.Fatalf("invalid OpenAI base URL normalization: %v", err)
			}
			verified, err := p.Probe(ctx, backendservice.ProbeInput{BaseURL: origin, ConfiguredProvider: tc.mode})
			if err != nil {
				t.Fatal(err)
			}
			if verified.Snapshot.HealthState != catalog.HealthHealthy || verified.Snapshot.EffectiveProvider != catalog.ProviderGenericOpenAI {
				t.Fatalf("unexpected probe state %s / %s", verified.Snapshot.HealthState, verified.Snapshot.EffectiveProvider)
			}
			db, err := store.Open(ctx, filepath.Join(t.TempDir(), "interop.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			repo, err := catalog.NewRepository(db.DB(), bytes.Repeat([]byte{0x5a}, 32))
			if err != nil {
				t.Fatal(err)
			}
			b, err := repo.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
				Name: tc.name, BaseURL: up.URL, ConfiguredProvider: tc.mode, Credential: catalog.NoCredential(), Probe: verified.Snapshot,
			})
			if err != nil {
				t.Fatal(err)
			}
			physical, err := repo.ListModels(ctx, b.ID)
			if err != nil || len(physical) != 1 || physical[0].UpstreamModelID != tc.id || physical[0].Availability != catalog.ModelAvailable {
				t.Fatalf("bad catalog: %+v / %v", physical, err)
			}
			var meta struct {
				Runtime      json.RawMessage                   `json:"runtime_context_window"`
				Capabilities map[string]struct{ State string } `json:"capabilities"`
			}
			if json.Unmarshal([]byte(physical[0].MetadataJSON), &meta) != nil || meta.Runtime != nil || meta.Capabilities["openai_models"].State != "supported" || meta.Capabilities["chat_completions"].State != "unknown" || meta.Capabilities["tool_calling"].State != "unknown" {
				t.Fatal("catalog evidence claimed unobserved capabilities or capacity")
			}
			logical, err := repo.CreateLogicalModel(ctx, catalog.CreateLogicalModelInput{Name: "chat/coder", Enabled: true, Targets: []catalog.RouteTargetInput{{PhysicalModelID: physical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 1}}})
			if err != nil {
				t.Fatal(err)
			}
			grants := []string{logical.ID}
			public, err := repo.ListRoutableLogicalModels(ctx, grants)
			if err != nil || len(public) != 1 || public[0].Name != logical.Name || public[0].ContextLength != 0 {
				t.Fatalf("bad public catalog: %+v / %v", public, err)
			}
			dispatch, err := repo.GetDispatchModel(ctx, logical.Name, grants)
			if err != nil || len(dispatch.Targets) != 1 || dispatch.Targets[0].UpstreamModelID != tc.id {
				t.Fatalf("bad dispatch: %+v / %v", dispatch, err)
			}
			if hidden, err := repo.ListRoutableLogicalModels(ctx, nil); err != nil || len(hidden) != 0 {
				t.Fatal("ungranted model visible")
			}
		})
	}
}
