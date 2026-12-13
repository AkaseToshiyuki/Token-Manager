package backendservice_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/backendservice"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestHealthLoadDrivesChatSessionPlacement(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "load.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo, err := catalog.NewRepository(db.DB(), bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	prober, err := backendservice.NewProber(backendservice.Options{})
	if err != nil {
		t.Fatal(err)
	}
	broker := scheduler.NewBroker()
	health, err := backendservice.NewActiveHealthService(repo, prober, backendservice.ActiveHealthOptions{OnLoad: broker.ObserveLoad})
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := inference.NewService(repo, broker, inference.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var busy, scrapes atomic.Int32
	var targets []catalog.RouteTargetInput
	var ids []string
	for i := range 2 {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Session-ID") != "" {
				t.Error("invalid credential or leaked session header")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/health":
				w.WriteHeader(http.StatusOK)
			case "/v1/models":
				fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
			case "/metrics":
				scrapes.Add(1)
				if busy.Load() == -1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				wait := 0
				if busy.Load() == int32(i) {
					wait = 2
				}
				fmt.Fprintf(w, "vllm:num_requests_running 0\nvllm:num_requests_waiting %d\n", wait)
			case "/v1/chat/completions":
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"instance-%d"},"finish_reason":"stop"}]}`, i)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		probe, err := prober.Probe(ctx, backendservice.ProbeInput{
			BaseURL: server.URL, ConfiguredProvider: catalog.ProviderVLLM, BearerToken: []byte("fixture"),
		})
		if err != nil {
			t.Fatal(err)
		}
		b, err := repo.CreateFromVerifiedProbe(ctx, catalog.CreateVerifiedBackendInput{
			Name: fmt.Sprintf("instance-%d", i), BaseURL: server.URL, ConfiguredProvider: catalog.ProviderVLLM,
			Credential: catalog.BearerCredential([]byte("fixture")), Probe: probe.Snapshot,
		})
		if err != nil {
			t.Fatal(err)
		}
		models, err := repo.ListModels(ctx, b.ID)
		if err != nil || len(models) != 1 {
			t.Fatalf("models: %d %v", len(models), err)
		}
		targets = append(targets, catalog.RouteTargetInput{PhysicalModelID: models[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 4})
		ids = append(ids, b.ID)
	}
	route, err := repo.CreateLogicalModel(ctx, catalog.CreateLogicalModelInput{Name: "route", Enabled: true, Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	observe := func(index int32) {
		t.Helper()
		busy.Store(index)
		before := scrapes.Load()
		for _, id := range ids {
			h, err := health.CheckBackend(ctx, id)
			if err != nil || h.Health != catalog.HealthHealthy {
				t.Fatalf("health %s: %v", h.Health, err)
			}
		}
		if scrapes.Load() != before+2 {
			t.Fatal("expected one scrape per backend")
		}
	}
	chat := func(session string, want int) {
		t.Helper()
		before := scrapes.Load()
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"route","messages":[{"role":"user","content":"fixture"}]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Session-ID", session)
		w := httptest.NewRecorder()
		gateway.ServeChat(w, r, apikey.Principal{APIKeyID: "key-1", ModelGrants: []string{route.ID}})
		if w.Code != 200 || !strings.Contains(w.Body.String(), fmt.Sprintf("instance-%d", want)) {
			t.Fatalf("expected instance %d, status %d", want, w.Code)
		}
		if scrapes.Load() != before {
			t.Fatal("inference triggered metrics request")
		}
	}
	observe(0)
	chat("one", 1)
	chat("two", 1)
	observe(1)
	chat("one", 1)
	chat("three", 0)
	observe(-1)
	chat("four", 0)
}
