package catalog

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

func TestListRoutableLogicalModelsAppliesGrantAndLiveTargetMatrix(t *testing.T) {
	repository, _, clock, _ := newTestRepository(t)
	ctx := context.Background()

	createLogical := func(name string, enabled bool, targets ...RouteTargetInput) LogicalModel {
		t.Helper()
		model, err := repository.CreateLogicalModel(ctx, CreateLogicalModelInput{
			Name: name, Enabled: enabled, Targets: targets,
		})
		if err != nil {
			t.Fatalf("create LogicalModel %s: %v", name, err)
		}
		return model
	}
	degrade := func(backend Backend, failures int) {
		t.Helper()
		for index := 0; index < failures; index++ {
			attempt, err := repository.BeginHealthProbe(ctx, backend.ID, backend.Revision, healthstate.DefaultPolicy())
			if err != nil {
				t.Fatalf("begin health failure for %s: %v", backend.Name, err)
			}
			clock.Advance(time.Millisecond)
			if _, err := repository.CompleteHealthProbe(ctx, attempt, HealthProbeObservation{
				Signal: ProbeHardFailure, LatencyMillis: 10, ReasonCode: ReasonTransportFailure,
			}); err != nil {
				t.Fatalf("complete health failure for %s: %v", backend.Name, err)
			}
		}
	}

	_, healthyPhysical := createBackendModels(t, repository, "healthy", "http://localhost:8700", "healthy-model")
	healthy := createLogical("b/healthy", true, RouteTargetInput{
		PhysicalModelID: healthyPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	unauthorized := createLogical("c/not-granted", true, RouteTargetInput{
		PhysicalModelID: healthyPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})

	degradedBackend, degradedPhysical := createBackendModels(t, repository, "degraded", "http://localhost:8701", "degraded-model")
	degraded := createLogical("a/degraded", true, RouteTargetInput{
		PhysicalModelID: degradedPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	degrade(degradedBackend, 1)

	unhealthyBackend, unhealthyPhysical := createBackendModels(t, repository, "unhealthy", "http://localhost:8702", "unhealthy-model")
	unhealthy := createLogical("d/unhealthy", true, RouteTargetInput{
		PhysicalModelID: unhealthyPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	degrade(unhealthyBackend, healthstate.DefaultPolicy().HardFailureThreshold)
	routeDisabled := createLogical("d2/route-disabled", true,
		RouteTargetInput{
			PhysicalModelID: healthyPhysical[0].ID, Enabled: false, Weight: 100, MaxConcurrency: 2,
		},
		RouteTargetInput{
			PhysicalModelID: unhealthyPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
		},
	)

	disabledBackend, disabledPhysical := createBackendModels(t, repository, "disabled", "http://localhost:8703", "disabled-model")
	disabledBackendModel := createLogical("e/backend-disabled", true, RouteTargetInput{
		PhysicalModelID: disabledPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	if _, err := repository.Disable(ctx, disabledBackend.ID, disabledBackend.Revision); err != nil {
		t.Fatal(err)
	}

	unavailableBackend, unavailablePhysical := createBackendModels(t, repository, "unavailable", "http://localhost:8704", "old-model")
	unavailable := createLogical("f/unavailable", true, RouteTargetInput{
		PhysicalModelID: unavailablePhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	clock.Advance(time.Millisecond)
	if err := repository.ReconcileModels(ctx, unavailableBackend.ID, unavailableBackend.Revision, clock.Now(), ModelDiscoveryResult{
		Complete: true, Models: []DiscoveredModel{{UpstreamModelID: "replacement", MetadataJSON: `{}`}},
	}); err != nil {
		t.Fatal(err)
	}

	disabledLogical := createLogical("g/logical-disabled", false, RouteTargetInput{
		PhysicalModelID: healthyPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	archivedLogical := createLogical("h/logical-archived", true, RouteTargetInput{
		PhysicalModelID: healthyPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	if err := repository.ArchiveLogicalModel(ctx, archivedLogical.ID, archivedLogical.Revision); err != nil {
		t.Fatal(err)
	}

	archivedBackend, archivedPhysical := createBackendModels(t, repository, "archived", "http://localhost:8705", "archived-model")
	archivedBackendModel := createLogical("i/backend-archived", true, RouteTargetInput{
		PhysicalModelID: archivedPhysical[0].ID, Enabled: true, Weight: 100, MaxConcurrency: 2,
	})
	if err := repository.Archive(ctx, archivedBackend.ID, archivedBackend.Revision); err != nil {
		t.Fatal(err)
	}

	grants := []string{
		healthy.ID, degraded.ID, unhealthy.ID, routeDisabled.ID, disabledBackendModel.ID, unavailable.ID,
		disabledLogical.ID, archivedLogical.ID, archivedBackendModel.ID,
	}
	models, err := repository.ListRoutableLogicalModels(ctx, grants)
	if err != nil {
		t.Fatal(err)
	}
	want := []RoutableLogicalModel{
		{ID: degraded.ID, Name: degraded.Name, CreatedAt: degraded.CreatedAt},
		{ID: healthy.ID, Name: healthy.Name, CreatedAt: healthy.CreatedAt},
	}
	if !reflect.DeepEqual(models, want) {
		t.Fatalf("routable models = %+v, want %+v; unauthorized=%s", models, want, unauthorized.ID)
	}
}

func TestListRoutableLogicalModelsRejectsUntrustedGrantShape(t *testing.T) {
	repository, _, _, _ := newTestRepository(t)
	for name, grants := range map[string][]string{
		"blank":     {""},
		"oversized": {string(make([]byte, 129))},
		"duplicate": {"same", "same"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := repository.ListRoutableLogicalModels(context.Background(), grants); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want invalid input", err)
			}
		})
	}
	empty, err := repository.ListRoutableLogicalModels(context.Background(), nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty grants = %#v, %v", empty, err)
	}
}

func TestRoutableModelsAdvertiseMediaConservatively(t *testing.T) {
	repo, database, _, _ := newTestRepository(t)
	ctx := context.Background()
	_, models := createBackendModels(t, repo, "vision-test", "http://localhost:8700", "first", "second")
	targets := []RouteTargetInput{
		{PhysicalModelID: models[0].ID, Enabled: true, Weight: 1, MaxConcurrency: 1},
		{PhysicalModelID: models[1].ID, Enabled: true, Weight: 1, MaxConcurrency: 1},
	}
	model, err := repo.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "local", Enabled: true, Targets: targets})
	if err != nil {
		t.Fatal(err)
	}
	check := func(vision, video bool) {
		t.Helper()
		rows, err := repo.ListRoutableLogicalModels(ctx, []string{model.ID})
		if err != nil || len(rows) != 1 || rows[0].SupportsVision != vision || rows[0].SupportsVideo != video {
			t.Fatalf("want vision=%v video=%v, got %+v, %v", vision, video, rows, err)
		}
	}
	run := func(q string, a ...any) {
		t.Helper()
		if _, err := database.DB().ExecContext(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	check(false, false)
	run("UPDATE physical_models SET metadata_json=?", `{"capabilities":{"vision":{"state":"supported"}}}`)
	check(true, false)
	run("UPDATE route_targets SET policy=? WHERE physical_model_id=?", `{"capabilities":{"vision":false}}`, models[0].ID)
	check(false, false)
	run("UPDATE route_targets SET enabled=0 WHERE physical_model_id=?", models[0].ID)
	check(true, false)
	run("UPDATE physical_models SET metadata_json='{}'")
	check(false, false)
	run("UPDATE route_targets SET policy=? WHERE physical_model_id=?", `{"capabilities":{"vision":true}}`, models[1].ID)
	check(true, false)
	run("UPDATE physical_models SET metadata_json=?", `{"capabilities":{"video":{"state":"supported"}}}`)
	check(true, true)
	run("UPDATE route_targets SET policy=? WHERE physical_model_id=?", `{"capabilities":{"video":false}}`, models[1].ID)
	check(false, false)
	run("UPDATE physical_models SET metadata_json='{}'")
	run("UPDATE route_targets SET policy=? WHERE physical_model_id=?", `{"capabilities":{"video":true}}`, models[1].ID)
	check(false, true)
}

func TestRoutableModelEffortIntersection(t *testing.T) {
	repo, db, _, _ := newTestRepository(t)
	ctx := context.Background()
	backend, models := createBackendModels(t, repo, "effort", "http://localhost:8700", "local/DeepSeek-V4.1-Flash-1214", "other")
	m, err := repo.CreateLogicalModel(ctx, CreateLogicalModelInput{Name: "local", Enabled: true, Targets: []RouteTargetInput{
		{PhysicalModelID: models[0].ID, Enabled: true, Weight: 1, MaxConcurrency: 1},
		{PhysicalModelID: models[1].ID, Enabled: true, Weight: 1, MaxConcurrency: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		rows, err := repo.ListRoutableLogicalModels(ctx, []string{m.ID})
		if err != nil || len(rows) != 1 || rows[0].FullReasoningEffort != want {
			t.Fatalf("want full effort %v, got %+v, %v", want, rows, err)
		}
	}
	check(false)
	if _, err := db.DB().ExecContext(ctx, "UPDATE route_targets SET enabled=0 WHERE physical_model_id=?", models[1].ID); err != nil {
		t.Fatal(err)
	}
	check(true)
	probe := verifiedSnapshot(repo.now(), []DiscoveredModel{{UpstreamModelID: models[0].UpstreamModelID, MetadataJSON: "{}"}})
	probe.EffectiveProvider = ProviderLlamaCPP
	probe.ProviderEvidence = []ProviderEvidence{canonicalEvidence(ProviderLlamaCPP, probe.ObservedAt)}
	if _, err := repo.UpdateFromVerifiedProbe(ctx, backend.ID, backend.Revision, UpdateVerifiedBackendInput{
		Name: backend.Name, BaseURL: backend.BaseURL, ConfiguredProvider: ProviderAuto,
		Credential: PreserveCredential(), Probe: probe,
	}); err != nil {
		t.Fatal(err)
	}
	check(false)
}
