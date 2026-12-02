package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestInstalledDSHModelDiscovery(t *testing.T) {
	modules := os.Getenv("TOKENMANAGER_DSH_MODULES")
	if modules == "" {
		t.Skip("set TOKENMANAGER_DSH_MODULES to DSH's node_modules")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"a","max_model_len":8192},{"id":"b","max_model_len":32768},{"id":"c","meta":{"n_ctx_train":131072}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	prober, err := backendservice.NewProber(backendservice.Options{})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := prober.Probe(ctx, backendservice.ProbeInput{BaseURL: up.URL, ConfiguredProvider: catalog.ProviderVLLM})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "tm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo, err := catalog.NewRepository(db.DB(), bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := repo.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{Name: "fixture", BaseURL: up.URL,
		ConfiguredProvider: catalog.ProviderVLLM, Probe: probe.Snapshot, Credential: catalog.NoCredential()})
	if err != nil {
		t.Fatal(err)
	}
	physical, err := repo.ListModels(ctx, backend.ID)
	if err != nil || len(physical) != 3 {
		t.Fatalf("physical models=%d, err=%v", len(physical), err)
	}
	auth := &stubOpenAIAuthenticator{principal: apikey.Principal{Scopes: []apikey.Scope{apikey.ScopeOpenAI}}}
	for _, group := range []struct {
		name  string
		items []catalog.PhysicalModel
	}{{"logical/known", physical[:2]}, {"logical/unknown", physical[1:]}} {
		var targets []catalog.RouteTargetInput
		for _, p := range group.items {
			targets = append(targets, catalog.RouteTargetInput{PhysicalModelID: p.ID, Enabled: true})
		}
		m, err := repo.CreateLogicalModel(ctx, catalog.CreateLogicalModelInput{Name: group.name, Enabled: true, Targets: targets})
		if err != nil {
			t.Fatal(err)
		}
		auth.principal.ModelGrants = append(auth.principal.ModelGrants, m.ID)
	}
	gw := httptest.NewServer(NewOpenAIHandler(auth, repo))
	defer gw.Close()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/dsh_context_smoke.mjs", modules, gw.URL)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("DSH discovery: %v: %s", err, output)
	}
	if auth.calls != 1 || string(auth.raw) != "fixture" {
		t.Fatalf("unexpected discovery authentication")
	}
}
